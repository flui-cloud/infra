package openstack

import (
	"slices"
	"strings"

	"github.com/flui-cloud/infra/contract"
	cloud "github.com/flui-cloud/infra/openstack"
	"github.com/flui-cloud/infra/protocol"
)

// usable are the regions where a server and its network can both be.
func (a *account) usable() []string {
	networks := a.Regions(cloud.Network)
	return slices.DeleteFunc(a.Regions(cloud.Compute), func(r string) bool { return !slices.Contains(networks, r) })
}

// disks says whether a region has volumes.
func (a *account) disks(region string) bool {
	return slices.Contains(a.Regions(cloud.BlockStorage), region)
}

func location(region string) contract.Location {
	return contract.Location{ID: region, Name: region, Available: true}
}

// resolve turns what a person chose into a region of this account.
func (a *account) resolve(where string) (string, error) {
	where = strings.TrimSpace(where)
	if where == "" {
		return "", protocol.Invalid("location", "Choose a location.")
	}
	all := a.usable()
	for _, r := range all {
		if r == where {
			return r, nil
		}
	}
	for _, r := range all {
		if strings.EqualFold(r, where) {
			return r, nil
		}
	}
	return "", protocol.Invalid("location", "This project cannot use %s.", where)
}
