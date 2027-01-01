package openstack

import (
	"context"
	"encoding/json"
	"io"
	"net/url"
	"time"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/volumes"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/attachinterfaces"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/flavors"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/keypairs"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/limits"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/remoteconsoles"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/volumeattach"
	"github.com/gophercloud/gophercloud/v2/openstack/identity/v3/ec2credentials"
	"github.com/gophercloud/gophercloud/v2/openstack/image/v2/images"
	"github.com/gophercloud/gophercloud/v2/pagination"
)

type (
	Flavor     = flavors.Flavor
	Image      = images.Image
	KeyPair    = keypairs.KeyPair
	Interface  = attachinterfaces.Interface
	Attachment = volumeattach.VolumeAttachment
	Limits     = limits.Absolute
	Volume     = volumes.Volume
	StorageKey = ec2credentials.Credential
)

// Server is a machine as the compute service describes it. The library leaves
// the machine type and the addresses without a type, so they get one here.
type Server struct {
	servers.Server
	Machine struct {
		ID   string `json:"id"`
		Name string `json:"original_name"`
	}
	Networks map[string][]struct {
		Address string `json:"addr"`
		Version int    `json:"version"`
	}
}

func typed(o servers.Server) (Server, error) {
	out := Server{Server: o}
	if err := again(o.Flavor, &out.Machine); err != nil {
		return out, err
	}
	return out, again(o.Addresses, &out.Networks)
}

func again(from, to any) error {
	raw, err := json.Marshal(from)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, to)
}

type NewServer struct {
	Name     string
	Flavor   string
	Image    string
	Networks []string
	KeyName  string
	UserData string
	Metadata map[string]string
	Zone     string
	// Groups are the ids of the security groups of its ports.
	Groups []string
	// Disk is a volume to start from in place of an image. It goes with the
	// server.
	Disk string
	// ConfigDrive hands the first script over on a disk instead of the network.
	ConfigDrive bool
}

// ask makes a call to a service in a region.
func ask[T any](ctx context.Context, s *Session, kind, region string, call func(c *gophercloud.ServiceClient) (T, error)) (T, error) {
	c, err := s.in(kind, region)
	if err != nil {
		var none T
		return none, err
	}
	out, err := call(c)
	return out, refused(ctx, err)
}

// tell is ask for a call with nothing to read in its answer.
func tell(ctx context.Context, s *Session, kind, region string, call func(c *gophercloud.ServiceClient) error) error {
	_, err := ask(ctx, s, kind, region, func(c *gophercloud.ServiceClient) (struct{}, error) { return struct{}{}, call(c) })
	return err
}

// list reads every page of a list in a region.
func list[T any](ctx context.Context, s *Session, kind, region string, extract func(pagination.Page) ([]T, error),
	page func(c *gophercloud.ServiceClient, marker string) pagination.Pager) ([]T, error) {
	c, err := s.in(kind, region)
	if err != nil {
		return nil, err
	}
	return every(ctx, func(marker string) pagination.Pager { return page(c, marker) }, extract)
}

// part keeps an id inside its place in an address: the library joins what it
// is given.
func part(id string) string { return url.PathEscape(id) }

func (s *Session) Servers(ctx context.Context, region string) ([]Server, error) {
	return list(ctx, s, Compute, region, func(p pagination.Page) ([]Server, error) {
		found, err := servers.ExtractServers(p)
		out := make([]Server, 0, len(found))
		for _, o := range found {
			one, err := typed(o)
			if err != nil {
				return nil, err
			}
			out = append(out, one)
		}
		return out, err
	}, func(c *gophercloud.ServiceClient, marker string) pagination.Pager {
		return servers.List(c, servers.ListOpts{Marker: marker})
	})
}

func (s *Session) Server(ctx context.Context, region, id string) (Server, error) {
	return ask(ctx, s, Compute, region, func(c *gophercloud.ServiceClient) (Server, error) {
		o, err := servers.Get(ctx, c, part(id)).Extract()
		if err != nil {
			return Server{}, err
		}
		return typed(*o)
	})
}

func (s *Session) CreateServer(ctx context.Context, region string, n NewServer) (string, error) {
	networks := make([]servers.Network, 0, len(n.Networks))
	for _, id := range n.Networks {
		networks = append(networks, servers.Network{UUID: id})
	}
	opts := servers.CreateOpts{Name: n.Name, FlavorRef: n.Flavor, ImageRef: n.Image, Networks: networks, Metadata: n.Metadata, AvailabilityZone: n.Zone,
		SecurityGroups: n.Groups}
	if n.UserData != "" {
		opts.UserData = []byte(n.UserData)
	}
	if n.ConfigDrive {
		opts.ConfigDrive = new(true)
	}
	if n.Disk != "" {
		opts.BlockDevice = []servers.BlockDevice{{SourceType: servers.SourceVolume, DestinationType: servers.DestinationVolume, UUID: n.Disk, DeleteOnTermination: true}}
	}
	return ask(ctx, s, Compute, region, func(c *gophercloud.ServiceClient) (string, error) {
		o, err := servers.Create(ctx, c, keypairs.CreateOptsExt{CreateOptsBuilder: opts, KeyName: n.KeyName}, nil).Extract()
		if err != nil {
			return "", err
		}
		return o.ID, nil
	})
}

func (s *Session) DeleteServer(ctx context.Context, region, id string) error {
	return tell(ctx, s, Compute, region, func(c *gophercloud.ServiceClient) error { return servers.Delete(ctx, c, part(id)).ExtractErr() })
}

func (s *Session) Start(ctx context.Context, region, id string) error {
	return tell(ctx, s, Compute, region, func(c *gophercloud.ServiceClient) error { return servers.Start(ctx, c, part(id)).ExtractErr() })
}

func (s *Session) Stop(ctx context.Context, region, id string) error {
	return tell(ctx, s, Compute, region, func(c *gophercloud.ServiceClient) error { return servers.Stop(ctx, c, part(id)).ExtractErr() })
}

func (s *Session) Reboot(ctx context.Context, region, id string) error {
	return tell(ctx, s, Compute, region, func(c *gophercloud.ServiceClient) error {
		return servers.Reboot(ctx, c, part(id), servers.RebootOpts{Type: servers.SoftReboot}).ExtractErr()
	})
}

// Rescue starts a server from another image. A cloud that gives no password
// for it answers with nothing at all, which the library reports as a bare
// io.EOF. A wrapped one is a cut connection.
func (s *Session) Rescue(ctx context.Context, region, id, image string) error {
	return tell(ctx, s, Compute, region, func(c *gophercloud.ServiceClient) error {
		if err := servers.Rescue(ctx, c, part(id), servers.RescueOpts{RescueImageRef: image}).Err; err != io.EOF {
			return err
		}
		return nil
	})
}

func (s *Session) Unrescue(ctx context.Context, region, id string) error {
	return tell(ctx, s, Compute, region, func(c *gophercloud.ServiceClient) error { return servers.Unrescue(ctx, c, part(id)).ExtractErr() })
}

func (s *Session) Console(ctx context.Context, region, id string, lines int) (string, error) {
	return ask(ctx, s, Compute, region, func(c *gophercloud.ServiceClient) (string, error) {
		return servers.ShowConsoleOutput(ctx, c, part(id), servers.ShowConsoleOutputOpts{Length: lines}).Extract()
	})
}

// ConsoleURL is the address of a server's screen, which exists since version
// 2.6 of the service.
func (s *Session) ConsoleURL(ctx context.Context, region, id string) (string, error) {
	return ask(ctx, s, Compute, region, func(c *gophercloud.ServiceClient) (string, error) {
		c.Microversion = "2.6"
		out, err := remoteconsoles.Create(ctx, c, part(id), remoteconsoles.CreateOpts{
			Protocol: remoteconsoles.ConsoleProtocolVNC, Type: remoteconsoles.ConsoleTypeNoVNC}).Extract()
		if err != nil {
			return "", err
		}
		return out.URL, nil
	})
}

func (s *Session) Flavors(ctx context.Context, region string) ([]Flavor, error) {
	return list(ctx, s, Compute, region, flavors.ExtractFlavors, func(c *gophercloud.ServiceClient, marker string) pagination.Pager {
		return flavors.ListDetail(c, flavors.ListOpts{Marker: marker})
	})
}

func (s *Session) Limits(ctx context.Context, region string) (Limits, error) {
	return ask(ctx, s, Compute, region, func(c *gophercloud.ServiceClient) (Limits, error) {
		out, err := limits.Get(ctx, c, nil).Extract()
		if err != nil {
			return Limits{}, err
		}
		return out.Absolute, nil
	})
}

func (s *Session) KeyPairs(ctx context.Context, region string) ([]KeyPair, error) {
	return list(ctx, s, Compute, region, keypairs.ExtractKeyPairs, func(c *gophercloud.ServiceClient, _ string) pagination.Pager {
		return keypairs.List(c, nil)
	})
}

func (s *Session) CreateKeyPair(ctx context.Context, region, name, publicKey string) error {
	return tell(ctx, s, Compute, region, func(c *gophercloud.ServiceClient) error {
		return keypairs.Create(ctx, c, keypairs.CreateOpts{Name: name, PublicKey: publicKey}).Err
	})
}

func (s *Session) DeleteKeyPair(ctx context.Context, region, name string) error {
	return tell(ctx, s, Compute, region, func(c *gophercloud.ServiceClient) error { return keypairs.Delete(ctx, c, part(name), nil).ExtractErr() })
}

func (s *Session) Interfaces(ctx context.Context, region, server string) ([]Interface, error) {
	return list(ctx, s, Compute, region, attachinterfaces.ExtractInterfaces, func(c *gophercloud.ServiceClient, _ string) pagination.Pager {
		return attachinterfaces.List(c, part(server))
	})
}

func (s *Session) AttachInterface(ctx context.Context, region, server, network string) error {
	return tell(ctx, s, Compute, region, func(c *gophercloud.ServiceClient) error {
		return attachinterfaces.Create(ctx, c, part(server), attachinterfaces.CreateOpts{NetworkID: network}).Err
	})
}

func (s *Session) DetachInterface(ctx context.Context, region, server, port string) error {
	return tell(ctx, s, Compute, region, func(c *gophercloud.ServiceClient) error {
		return attachinterfaces.Delete(ctx, c, part(server), part(port)).ExtractErr()
	})
}

func (s *Session) Attachments(ctx context.Context, region, server string) ([]Attachment, error) {
	return list(ctx, s, Compute, region, volumeattach.ExtractVolumeAttachments, func(c *gophercloud.ServiceClient, _ string) pagination.Pager {
		return volumeattach.List(c, part(server))
	})
}

func (s *Session) AttachVolume(ctx context.Context, region, server, volume string) error {
	return tell(ctx, s, Compute, region, func(c *gophercloud.ServiceClient) error {
		return volumeattach.Create(ctx, c, part(server), volumeattach.CreateOpts{VolumeID: volume}).Err
	})
}

func (s *Session) DetachVolume(ctx context.Context, region, server, volume string) error {
	return tell(ctx, s, Compute, region, func(c *gophercloud.ServiceClient) error {
		return volumeattach.Delete(ctx, c, part(server), part(volume)).ExtractErr()
	})
}

// Images lists what the cloud itself publishes, not what the account uploaded.
func (s *Session) Images(ctx context.Context, region string) ([]Image, error) {
	return list(ctx, s, ImageService, region, images.ExtractImages, func(c *gophercloud.ServiceClient, marker string) pagination.Pager {
		return images.List(c, images.ListOpts{Visibility: images.ImageVisibilityPublic, Status: images.ImageStatusActive, Limit: 500, Marker: marker})
	})
}

func (s *Session) Volumes(ctx context.Context, region string) ([]Volume, error) {
	return list(ctx, s, BlockStorage, region, volumes.ExtractVolumes, func(c *gophercloud.ServiceClient, marker string) pagination.Pager {
		return volumes.List(c, volumes.ListOpts{Marker: marker})
	})
}

func (s *Session) Volume(ctx context.Context, region, id string) (Volume, error) {
	return ask(ctx, s, BlockStorage, region, func(c *gophercloud.ServiceClient) (Volume, error) {
		return plain(volumes.Get(ctx, c, part(id)).Extract())
	})
}

func (s *Session) CreateVolume(ctx context.Context, region, name string, sizeGb int, zone string, metadata map[string]string) (Volume, error) {
	return ask(ctx, s, BlockStorage, region, func(c *gophercloud.ServiceClient) (Volume, error) {
		return plain(volumes.Create(ctx, c, volumes.CreateOpts{Name: name, Size: sizeGb, AvailabilityZone: zone, Metadata: metadata}, nil).Extract())
	})
}

// ExtendVolume grows a volume. One in use can only grow with version 3.42 of
// the service.
func (s *Session) ExtendVolume(ctx context.Context, region, id string, sizeGb int, inUse bool) error {
	return tell(ctx, s, BlockStorage, region, func(c *gophercloud.ServiceClient) error {
		if inUse {
			c.Microversion = "3.42"
		}
		return volumes.ExtendSize(ctx, c, part(id), volumes.ExtendSizeOpts{NewSize: sizeGb}).ExtractErr()
	})
}

func (s *Session) DeleteVolume(ctx context.Context, region, id string) error {
	return tell(ctx, s, BlockStorage, region, func(c *gophercloud.ServiceClient) error { return volumes.Delete(ctx, c, part(id), nil).ExtractErr() })
}

// StorageKeys are the keys this user has for object storage.
func (s *Session) StorageKeys(ctx context.Context) ([]StorageKey, error) {
	c, user := identity(s.cloud, s.login.AuthURL), part(s.UserID())
	return every(ctx, func(string) pagination.Pager { return ec2credentials.List(c, user) }, ec2credentials.ExtractCredentials)
}

func (s *Session) CreateStorageKey(ctx context.Context) (StorageKey, error) {
	c := identity(s.cloud, s.login.AuthURL)
	out, err := plain(ec2credentials.Create(ctx, c, part(s.UserID()), ec2credentials.CreateOpts{TenantID: s.ProjectID()}).Extract())
	return out, refused(ctx, err)
}

func plain[T any](v *T, err error) (T, error) {
	if err != nil || v == nil {
		var none T
		return none, err
	}
	return *v, nil
}

// When is a time that may be missing from an answer.
func When(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	t = t.UTC()
	return &t
}
