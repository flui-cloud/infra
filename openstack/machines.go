package openstack

import (
	"context"
	"net/http"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack/blockstorage/v3/volumes"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/flavors"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/remoteconsoles"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/servers"
	"github.com/gophercloud/gophercloud/v2/openstack/image/v2/images"
	"github.com/gophercloud/gophercloud/v2/pagination"
)

// withSpecs is the version of the compute service that says what a machine type
// has beside its size.
const withSpecs = "2.61"

// FlavorsInFull lists the machine types with what the cloud says about them. An
// older cloud, or one that keeps it to itself, leaves that out.
func (s *Session) FlavorsInFull(ctx context.Context, region string) ([]Flavor, error) {
	version, err := s.speaks(ctx, region)
	if err != nil {
		return nil, err
	}
	return list(ctx, s, Compute, region, flavors.ExtractFlavors, func(c *gophercloud.ServiceClient, marker string) pagination.Pager {
		c.Microversion = version
		return flavors.ListDetail(c, flavors.ListOpts{Marker: marker})
	})
}

// speaks asks once per region whether the compute service knows withSpecs.
func (s *Session) speaks(ctx context.Context, region string) (string, error) {
	s.mu.Lock()
	plain, known := s.plain[region]
	s.mu.Unlock()
	if !known {
		err := tell(ctx, s, Compute, region, func(c *gophercloud.ServiceClient) error {
			c.Microversion = withSpecs
			err := flavors.ListDetail(c, flavors.ListOpts{Limit: 1}).EachPage(ctx, func(context.Context, pagination.Page) (bool, error) { return false, nil })
			if plain = gophercloud.ResponseCodeIs(err, http.StatusNotAcceptable); plain {
				return nil
			}
			return err
		})
		if err != nil {
			return "", err
		}
		s.mu.Lock()
		s.plain[region] = plain
		s.mu.Unlock()
	}
	if plain {
		return "", nil
	}
	return withSpecs, nil
}

// Screen is the address of a server's screen, in one of the ways a cloud can
// offer it.
func (s *Session) Screen(ctx context.Context, region, id string, way remoteconsoles.ConsoleProtocol, kind remoteconsoles.ConsoleType) (string, error) {
	return ask(ctx, s, Compute, region, func(c *gophercloud.ServiceClient) (string, error) {
		c.Microversion = "2.6"
		out, err := remoteconsoles.Create(ctx, c, part(id), remoteconsoles.CreateOpts{Protocol: way, Type: kind}).Extract()
		if err != nil {
			return "", err
		}
		return out.URL, nil
	})
}

// ForceDeleteServer deletes a server the cloud only put aside when it was asked
// to delete it.
func (s *Session) ForceDeleteServer(ctx context.Context, region, id string) error {
	return tell(ctx, s, Compute, region, func(c *gophercloud.ServiceClient) error { return servers.ForceDelete(ctx, c, part(id)).ExtractErr() })
}

// AllImages lists every image the project can start a server from: the ones of
// the cloud, its own, and the ones others share with it.
func (s *Session) AllImages(ctx context.Context, region string) ([]Image, error) {
	return list(ctx, s, ImageService, region, images.ExtractImages, func(c *gophercloud.ServiceClient, marker string) pagination.Pager {
		return images.List(c, images.ListOpts{Status: images.ImageStatusActive, Limit: 500, Marker: marker})
	})
}

// CreateSystemVolume makes a volume that holds an image.
func (s *Session) CreateSystemVolume(ctx context.Context, region, name string, sizeGb int, image, zone string, metadata map[string]string) (Volume, error) {
	return ask(ctx, s, BlockStorage, region, func(c *gophercloud.ServiceClient) (Volume, error) {
		return plain(volumes.Create(ctx, c, volumes.CreateOpts{Name: name, Size: sizeGb, ImageID: image, AvailabilityZone: zone, Metadata: metadata}, nil).Extract())
	})
}
