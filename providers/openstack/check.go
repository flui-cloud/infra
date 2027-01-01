package openstack

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	cloud "github.com/flui-cloud/infra/openstack"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/rest"
)

// outlook is what one region can do for Flui.
type outlook struct {
	site   site
	way    way
	no     *protocol.Error
	limits []contract.Limit
	absent []string
}

func (a *account) foresee(ctx context.Context, region string) (outlook, error) {
	out := outlook{}
	var images []cloud.Image
	err := module.Together(ctx,
		func(ctx context.Context) (err error) { out.site, err = a.survey(ctx, region); return err },
		func(ctx context.Context) (err error) { out.limits, err = a.limits(ctx, region); return err },
		module.Into(&images, func(ctx context.Context) ([]cloud.Image, error) { return a.AllImages(ctx, region) }))
	if err != nil {
		return out, err
	}
	for _, r := range releases {
		if r.choose(images) == nil {
			out.absent = append(out.absent, r.absent(region))
		}
	}
	out.limits = append(out.limits, out.site.limits()...)
	if out.way, err = a.reach(out.site); err == nil {
		_, err = a.door(ctx, out.site, nil)
	}
	// What the cloud cannot do is told to the person. A call that failed is not
	// that.
	if err != nil && (!errors.As(err, &out.no) || out.no.Code != protocol.InvalidRequest && out.no.Code != protocol.NotSupported) {
		return out, err
	}
	return out, nil
}

// limits are those of the servers and the volumes, where the cloud tells them.
func (a *account) limits(ctx context.Context, region string) ([]contract.Limit, error) {
	out := []contract.Limit{}
	add := func(name string, used, most int) {
		if most > 0 {
			out = append(out, contract.Limit{Name: name, Location: region, Used: used, Max: most})
		}
	}
	l, err := a.Limits(ctx, region)
	if err = optional(err); err != nil {
		return nil, err
	}
	add("vcpu", l.TotalCoresUsed, l.MaxTotalCores)
	add("servers", l.TotalInstancesUsed, l.MaxTotalInstances)
	add("memory", l.TotalRAMUsed/1024, l.MaxTotalRAMSize/1024)
	if a.disks(region) {
		v, err := a.StorageLimits(ctx, region)
		if err = optional(err); err != nil {
			return nil, err
		}
		add("volumes", v.TotalVolumesUsed, v.MaxTotalVolumes)
		add("volume-gb", v.TotalGigabytesUsed, v.MaxTotalVolumeGigabytes)
	}
	return out, nil
}

func (s site) limits() []contract.Limit {
	out := []contract.Limit{}
	for _, one := range [][2]string{{"networks", "network"}, {"routers", "router"}, {"floating-addresses", "floatingip"}, {"security-groups", "security_group"}} {
		if q, told := s.quotas[one[1]]; told && q.Limit >= 0 && q.Used != nil {
			out = append(out, contract.Limit{Name: one[0], Location: s.region, Used: *q.Used, Max: q.Limit})
		}
	}
	return out
}

func check(ctx context.Context, c *protocol.Connection, _ module.None) (contract.ConnectionReport, error) {
	out := contract.ConnectionReport{Unavailable: []contract.MissingMethod{}, Locations: []contract.Location{}, Limits: []contract.Limit{}, Warnings: []contract.Warning{}}
	a, err := open(ctx, c)
	if err != nil {
		return out, err
	}
	out.Hosts = rest.Hosts(a.signIn)
	out.Account = contract.Account{Fingerprint: "openstack:" + a.ProjectID(), Label: a.ProjectName(), Kind: contract.AccountUnknown}
	regions := a.usable()
	if len(regions) == 0 {
		return out, a.nowhere()
	}
	slices.Sort(regions)
	all, err := module.Everywhere(ctx, regions, a.foresee)
	if err != nil {
		return out, err
	}
	if first := all[0].no; first != nil && first.Field != "" && !slices.ContainsFunc(all, func(o outlook) bool { return o.no == nil }) {
		// Nothing works until the person writes this one thing.
		return out, first
	}
	out.Unavailable = a.unavailable(all)
	if len(all) > 1 {
		out.Warnings = append(out.Warnings, unusable(all)...)
	}
	for _, o := range all {
		l := location(o.site.region)
		l.Available = o.no == nil
		out.Locations = append(out.Locations, l)
		out.Limits = append(out.Limits, o.limits...)
		out.Warnings = append(out.Warnings, a.warnings(o)...)
	}
	ends, err := a.Ends(ctx)
	if ends != nil {
		out.Warnings = append(out.Warnings, contract.Warning{Code: "credential_expires", At: ends,
			Message: "The application credential stops working on " + ends.Format("2 January 2006") + ". Make a new one before that day."})
	}
	return out, err
}

func (a *account) nowhere() error {
	if a.Unplaced(cloud.Compute) {
		return protocol.Errorf(protocol.NotSupported, "This cloud names no region for its services, and Flui needs one.")
	}
	return protocol.Errorf(protocol.PermissionDenied, "The sign-in works, but this project has no region with both servers and networks. Ask whoever runs the cloud.")
}

// makes are the methods that change something.
var makes = []string{"servers.create", "servers.delete", "servers.power", "sshKeys.ensure", "sshKeys.delete", "networks.create", "networks.delete",
	"networks.addSubnet", "networks.deleteSubnet", "networks.attachServer", "networks.detachServer", "resources.delete"}

var onVolumes = []string{"volumes.list", "volumes.get", "volumes.expand", "volumes.detach", "volumes.delete"}

func (a *account) unavailable(all []outlook) []contract.MissingMethod {
	out := []contract.MissingMethod{}
	add := func(reason string, methods ...string) {
		for _, m := range methods {
			if !slices.ContainsFunc(out, func(o contract.MissingMethod) bool { return o.Method == m }) {
				out = append(out, contract.MissingMethod{Method: m, Reason: reason})
			}
		}
	}
	// Other names of roles mean something else on every cloud.
	roles := a.Roles()
	if len(roles) > 0 && !slices.ContainsFunc(roles, func(r string) bool { return !strings.EqualFold(r, "reader") }) {
		add("This credential can only read. Create one with a role that can make servers.", append(slices.Clone(makes), onVolumes[2:]...)...)
	}
	if !slices.ContainsFunc(all, func(o outlook) bool { return o.no == nil }) {
		add(all[0].no.Message, "servers.create", "networks.create")
	}
	if len(a.Regions(cloud.BlockStorage)) == 0 {
		add("This cloud offers no volumes.", onVolumes...)
	}
	return out
}

// unusable says each reason once, with every region it is true for.
func unusable(all []outlook) []contract.Warning {
	reasons, regions := []string{}, map[string][]string{}
	for _, o := range all {
		if o.no == nil {
			continue
		}
		if len(regions[o.no.Message]) == 0 {
			reasons = append(reasons, o.no.Message)
		}
		regions[o.no.Message] = append(regions[o.no.Message], o.site.region)
	}
	out := []contract.Warning{}
	for _, why := range reasons {
		out = append(out, contract.Warning{Code: "region_not_usable", Message: "Not usable now: " + strings.Join(regions[why], ", ") + ". " + why})
	}
	return out
}

func (a *account) warnings(o outlook) []contract.Warning {
	out := []contract.Warning{}
	region := o.site.region
	for _, text := range o.absent {
		out = append(out, contract.Warning{Code: "no_ubuntu_image", Message: text})
	}
	if !a.disks(region) {
		out = append(out, contract.Warning{Code: "no_block_storage", Message: region + " offers no volumes. Servers can be made there, without disks for data, and only with machines that have a disk of their own."})
	}
	if o.no == nil && a.private(o) {
		out = append(out, contract.Warning{Code: "address_not_public", Message: "The public addresses of " + region +
			" look like those of an internal network. Applications may not be reached from the internet, and automatic certificates may not work."})
	}
	return out
}

// private looks at the range of the public network, and where the cloud hides
// it, at the addresses it gave already.
func (a *account) private(o outlook) bool {
	n := o.way.network
	return o.site.closed(n.ID) || slices.ContainsFunc(o.site.given, func(one cloud.Address) bool {
		return one.FloatingNetworkID == n.ID && private(one.FloatingIP)
	})
}
