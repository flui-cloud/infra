package openstack

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/url"
	"time"
)

// Server is a machine as the compute service describes it.
type Server struct {
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	Status    string            `json:"status"`
	Created   *time.Time        `json:"created"`
	Updated   string            `json:"updated"`
	Metadata  map[string]string `json:"metadata"`
	Zone      string            `json:"OS-EXT-AZ:availability_zone"`
	KeyName   string            `json:"key_name"`
	TaskState string            `json:"OS-EXT-STS:task_state"`
	Flavor    struct {
		ID   string `json:"id"`
		Name string `json:"original_name"`
	} `json:"flavor"`
	Fault struct {
		Message string `json:"message"`
	} `json:"fault"`
	Addresses map[string][]struct {
		Address string `json:"addr"`
		Version int    `json:"version"`
	} `json:"addresses"`
	Volumes []struct {
		ID string `json:"id"`
	} `json:"os-extended-volumes:volumes_attached"`
}

type Flavor struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	VCPUs  int    `json:"vcpus"`
	RAM    int    `json:"ram"`
	DiskGb int    `json:"disk"`
}

type Image struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Visibility string    `json:"visibility"`
	Status     string    `json:"status"`
	CreatedAt  time.Time `json:"created_at"`
}

type KeyPair struct {
	Name        string `json:"name"`
	PublicKey   string `json:"public_key"`
	Fingerprint string `json:"fingerprint"`
}

type Interface struct {
	PortID    string `json:"port_id"`
	NetworkID string `json:"net_id"`
	FixedIPs  []struct {
		Address string `json:"ip_address"`
	} `json:"fixed_ips"`
}

type Attachment struct {
	ID       string `json:"id"`
	VolumeID string `json:"volumeId"`
	ServerID string `json:"serverId"`
	Device   string `json:"device"`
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
}

type Limits struct {
	MaxCores   int `json:"maxTotalCores"`
	UsedCores  int `json:"totalCoresUsed"`
	MaxServers int `json:"maxTotalInstances"`
	Servers    int `json:"totalInstancesUsed"`
}

func (s *Session) compute(ctx context.Context, region, method, path string, body, out any) error {
	return s.Do(ctx, Call{Service: Compute, Region: region, Method: method, Path: path, Body: body, Out: out})
}

func (s *Session) Servers(ctx context.Context, region string) ([]Server, error) {
	return pages[Server](ctx, s, Compute, region, "/servers/detail", "servers")
}

func (s *Session) Server(ctx context.Context, region, id string) (Server, error) {
	var out struct{ Server Server }
	err := s.compute(ctx, region, http.MethodGet, serverPath(id), nil, &out)
	return out.Server, err
}

func (s *Session) CreateServer(ctx context.Context, region string, n NewServer) (string, error) {
	networks := make([]map[string]string, 0, len(n.Networks))
	for _, id := range n.Networks {
		networks = append(networks, map[string]string{"uuid": id})
	}
	server := map[string]any{"name": n.Name, "flavorRef": n.Flavor, "imageRef": n.Image, "networks": networks, "metadata": n.Metadata}
	if n.KeyName != "" {
		server["key_name"] = n.KeyName
	}
	if n.UserData != "" {
		server["user_data"] = base64.StdEncoding.EncodeToString([]byte(n.UserData))
	}
	if n.Zone != "" {
		server["availability_zone"] = n.Zone
	}
	var out struct{ Server Server }
	err := s.compute(ctx, region, http.MethodPost, "/servers", map[string]any{"server": server}, &out)
	return out.Server.ID, err
}

func (s *Session) DeleteServer(ctx context.Context, region, id string) error {
	return s.compute(ctx, region, http.MethodDelete, serverPath(id), nil, nil)
}

// Act runs one of the compute service's actions on a server.
func (s *Session) Act(ctx context.Context, region, id string, action map[string]any, out any) error {
	return s.compute(ctx, region, http.MethodPost, serverPath(id)+"/action", action, out)
}

func (s *Session) Flavors(ctx context.Context, region string) ([]Flavor, error) {
	return pages[Flavor](ctx, s, Compute, region, "/flavors/detail", "flavors")
}

func (s *Session) Limits(ctx context.Context, region string) (Limits, error) {
	var out struct {
		Limits struct{ Absolute Limits }
	}
	err := s.compute(ctx, region, http.MethodGet, "/limits", nil, &out)
	return out.Limits.Absolute, err
}

func (s *Session) KeyPairs(ctx context.Context, region string) ([]KeyPair, error) {
	found, err := pages[struct{ Keypair KeyPair }](ctx, s, Compute, region, "/os-keypairs", "keypairs")
	out := make([]KeyPair, 0, len(found))
	for _, k := range found {
		out = append(out, k.Keypair)
	}
	return out, err
}

func (s *Session) CreateKeyPair(ctx context.Context, region, name, publicKey string) error {
	return s.compute(ctx, region, http.MethodPost, "/os-keypairs",
		map[string]any{"keypair": map[string]string{"name": name, "public_key": publicKey}}, nil)
}

func (s *Session) DeleteKeyPair(ctx context.Context, region, name string) error {
	return s.compute(ctx, region, http.MethodDelete, "/os-keypairs/"+url.PathEscape(name), nil, nil)
}

func (s *Session) Interfaces(ctx context.Context, region, server string) ([]Interface, error) {
	return pages[Interface](ctx, s, Compute, region, serverPath(server)+"/os-interface", "interfaceAttachments")
}

func (s *Session) AttachInterface(ctx context.Context, region, server, network string) error {
	return s.compute(ctx, region, http.MethodPost, serverPath(server)+"/os-interface",
		map[string]any{"interfaceAttachment": map[string]string{"net_id": network}}, nil)
}

func (s *Session) DetachInterface(ctx context.Context, region, server, port string) error {
	return s.compute(ctx, region, http.MethodDelete, serverPath(server)+"/os-interface/"+url.PathEscape(port), nil, nil)
}

func (s *Session) Attachments(ctx context.Context, region, server string) ([]Attachment, error) {
	return pages[Attachment](ctx, s, Compute, region, serverPath(server)+"/os-volume_attachments", "volumeAttachments")
}

func (s *Session) AttachVolume(ctx context.Context, region, server, volume string) error {
	return s.compute(ctx, region, http.MethodPost, serverPath(server)+"/os-volume_attachments",
		map[string]any{"volumeAttachment": map[string]string{"volumeId": volume}}, nil)
}

func (s *Session) DetachVolume(ctx context.Context, region, server, volume string) error {
	return s.compute(ctx, region, http.MethodDelete, serverPath(server)+"/os-volume_attachments/"+url.PathEscape(volume), nil, nil)
}

func (s *Session) Console(ctx context.Context, region, id string, lines int) (string, error) {
	var out struct{ Output string }
	err := s.Act(ctx, region, id, map[string]any{"os-getConsoleOutput": map[string]int{"length": lines}}, &out)
	return out.Output, err
}

// Images lists what the cloud itself publishes, not what the account uploaded.
func (s *Session) Images(ctx context.Context, region string) ([]Image, error) {
	return pages[Image](ctx, s, ImageService, region, "/v2/images?visibility=public&status=active&limit=500", "images")
}

type NetworkInfo struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Subnets  []string `json:"subnets"`
	Tags     []string `json:"tags"`
	Shared   bool     `json:"shared"`
	External bool     `json:"router:external"`
}

type SubnetInfo struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	NetworkID string `json:"network_id"`
	CIDR      string `json:"cidr"`
	Gateway   string `json:"gateway_ip"`
}

type Port struct {
	ID        string `json:"id"`
	DeviceID  string `json:"device_id"`
	Owner     string `json:"device_owner"`
	NetworkID string `json:"network_id"`
}

func (s *Session) network(ctx context.Context, region, method, path string, body, out any) error {
	return s.Do(ctx, Call{Service: Network, Region: region, Method: method, Path: "/v2.0" + path, Body: body, Out: out})
}

func (s *Session) Networks(ctx context.Context, region string) ([]NetworkInfo, error) {
	return pages[NetworkInfo](ctx, s, Network, region, "/v2.0/networks", "networks")
}

func (s *Session) NetworkByID(ctx context.Context, region, id string) (NetworkInfo, error) {
	var out struct{ Network NetworkInfo }
	err := s.network(ctx, region, http.MethodGet, networkPath(id), nil, &out)
	return out.Network, err
}

func (s *Session) CreateNetwork(ctx context.Context, region, name string) (NetworkInfo, error) {
	var out struct{ Network NetworkInfo }
	err := s.network(ctx, region, http.MethodPost, "/networks", map[string]any{"network": map[string]string{"name": name}}, &out)
	return out.Network, err
}

func (s *Session) TagNetwork(ctx context.Context, region, id string, tags []string) error {
	return s.network(ctx, region, http.MethodPut, networkPath(id)+"/tags", map[string]any{"tags": tags}, nil)
}

func (s *Session) DeleteNetwork(ctx context.Context, region, id string) error {
	return s.network(ctx, region, http.MethodDelete, networkPath(id), nil, nil)
}

func (s *Session) Subnets(ctx context.Context, region string) ([]SubnetInfo, error) {
	return pages[SubnetInfo](ctx, s, Network, region, "/v2.0/subnets", "subnets")
}

// CreateSubnet makes a subnet without a gateway: with one, a server on it
// would be handed a second default route that leads nowhere.
func (s *Session) CreateSubnet(ctx context.Context, region, network, name, cidr string) (SubnetInfo, error) {
	var out struct{ Subnet SubnetInfo }
	err := s.network(ctx, region, http.MethodPost, "/subnets", map[string]any{"subnet": map[string]any{
		"network_id": network, "name": name, "cidr": cidr, "ip_version": 4, "enable_dhcp": true, "gateway_ip": nil}}, &out)
	return out.Subnet, err
}

func (s *Session) DeleteSubnet(ctx context.Context, region, id string) error {
	return s.network(ctx, region, http.MethodDelete, "/subnets/"+url.PathEscape(id), nil, nil)
}

func (s *Session) Ports(ctx context.Context, region string) ([]Port, error) {
	return pages[Port](ctx, s, Network, region, "/v2.0/ports", "ports")
}

type Volume struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	SizeGb      int               `json:"size"`
	Status      string            `json:"status"`
	Metadata    map[string]string `json:"metadata"`
	CreatedAt   string            `json:"created_at"`
	Attachments []struct {
		ServerID string `json:"server_id"`
		Device   string `json:"device"`
	} `json:"attachments"`
}

func (s *Session) block(ctx context.Context, c Call) error {
	c.Service = BlockStorage
	return s.Do(ctx, c)
}

func (s *Session) Volumes(ctx context.Context, region string) ([]Volume, error) {
	return pages[Volume](ctx, s, BlockStorage, region, "/volumes/detail", "volumes")
}

func (s *Session) Volume(ctx context.Context, region, id string) (Volume, error) {
	var out struct{ Volume Volume }
	err := s.block(ctx, Call{Region: region, Method: http.MethodGet, Path: volumePath(id), Out: &out})
	return out.Volume, err
}

func (s *Session) CreateVolume(ctx context.Context, region, name string, sizeGb int, zone string, metadata map[string]string) (Volume, error) {
	volume := map[string]any{"name": name, "size": sizeGb, "metadata": metadata}
	if zone != "" {
		volume["availability_zone"] = zone
	}
	var out struct{ Volume Volume }
	err := s.block(ctx, Call{Region: region, Method: http.MethodPost, Path: "/volumes", Body: map[string]any{"volume": volume}, Out: &out})
	return out.Volume, err
}

// ExtendVolume grows a volume. One in use can only grow with version 3.42 of
// the service.
func (s *Session) ExtendVolume(ctx context.Context, region, id string, sizeGb int, inUse bool) error {
	c := Call{Region: region, Method: http.MethodPost, Path: volumePath(id) + "/action",
		Body: map[string]any{"os-extend": map[string]int{"new_size": sizeGb}}}
	if inUse {
		c.Head = map[string]string{"OpenStack-API-Version": "volume 3.42"}
	}
	return s.block(ctx, c)
}

func (s *Session) DeleteVolume(ctx context.Context, region, id string) error {
	return s.block(ctx, Call{Region: region, Method: http.MethodDelete, Path: volumePath(id)})
}

func (s *Session) SubnetByID(ctx context.Context, region, id string) (SubnetInfo, error) {
	var out struct{ Subnet SubnetInfo }
	err := s.network(ctx, region, http.MethodGet, "/subnets/"+url.PathEscape(id), nil, &out)
	return out.Subnet, err
}

func serverPath(id string) string  { return "/servers/" + url.PathEscape(id) }
func networkPath(id string) string { return "/networks/" + url.PathEscape(id) }
func volumePath(id string) string  { return "/volumes/" + url.PathEscape(id) }
