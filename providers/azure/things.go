package azure

import (
	"cmp"
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/runtime"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v9"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/network/armnetwork/v13"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

const (
	markTag = "flui-id"
	nameTag = "flui-name"
	// serverTag is, on the network card and on the address of a server, that
	// server: by it they go when it does.
	serverTag = "flui-server"

	succeeded = "Succeeded"
	failed    = "Failed"
	deleting  = "Deleting"
)

// thing is what everything in Azure has in common.
type thing struct {
	kind contract.ResourceType
	// name is how Azure calls it, and id that and its mark.
	id, name, title, region string
	// server is the one it goes with, for what has one.
	server, state string
	labels        contract.Labels
	made          time.Time
}

func thingOf(kind contract.ResourceType, name, location *string, tags map[string]*string, state string, made *time.Time) thing {
	all := map[string]string{}
	for k, v := range tags {
		all[k] = value(v)
	}
	t := thing{kind: kind, name: value(name), region: regionOf(value(location)), server: all[serverTag], state: state, labels: module.Untagged(all, markTag, nameTag, serverTag)}
	t.id, t.title, t.made = marked(t.name, all[markTag]), cmp.Or(all[nameTag], t.name), value(made)
	return t
}

// marked is the id of a thing. One that Flui did not make has its name only.
func marked(name, mark string) string {
	if mark == "" {
		return name
	}
	return name + ":" + mark
}

func (t thing) mark() string { _, m, _ := strings.Cut(t.id, ":"); return m }

func (t thing) ref() contract.Ref { return contract.Ref{ID: t.id, Location: t.region} }

func (t thing) resource() *contract.Resource {
	return &contract.Resource{Ref: t.ref(), Type: t.kind, Name: t.title, Role: t.labels[contract.LabelRole], Key: t.labels[contract.LabelKey], CreatedAt: t.made}
}

func (t thing) carries(want contract.Labels) bool { return module.Has(t.labels, want) }

func value[T any](p *T) T {
	var none T
	if p == nil {
		return none
	}
	return *p
}

func pointed(all map[string]string) map[string]*string {
	out := map[string]*string{}
	for k, v := range all {
		out[k] = &v
	}
	return out
}

func ofServer(v *armcompute.VirtualMachine) thing {
	p := orNew(v.Properties)
	return thingOf(contract.TypeServer, v.Name, v.Location, v.Tags, value(p.ProvisioningState), p.TimeCreated)
}

func ofDisk(d *armcompute.Disk) thing {
	p := orNew(d.Properties)
	return thingOf(contract.TypeVolume, d.Name, d.Location, d.Tags, value(p.ProvisioningState), p.TimeCreated)
}

func ofCard(i *armnetwork.Interface) thing {
	return thingOf(contract.TypeInterface, i.Name, i.Location, i.Tags, string(value(orNew(i.Properties).ProvisioningState)), nil)
}

func ofAddress(p *armnetwork.PublicIPAddress) thing {
	return thingOf(contract.TypeAddress, p.Name, p.Location, p.Tags, string(value(orNew(p.Properties).ProvisioningState)), nil)
}

func ofWall(g *armnetwork.SecurityGroup) thing {
	return thingOf(contract.TypeFirewall, g.Name, g.Location, g.Tags, string(value(orNew(g.Properties).ProvisioningState)), nil)
}

func ofNetwork(n *armnetwork.VirtualNetwork) thing {
	return thingOf(contract.TypeNetwork, n.Name, n.Location, n.Tags, string(value(orNew(n.Properties).ProvisioningState)), nil)
}

func orNew[T any](p *T) *T {
	if p == nil {
		return new(T)
	}
	return p
}

// leaf is the name at the end of a link. Azure does not write a link always
// with the same capitals.
func leaf(link *string) string {
	text := value(link)
	return strings.ToLower(text[strings.LastIndexByte(text, '/')+1:])
}

// link names a thing of this resource group to another.
func (a account) link(kind, name string) *string {
	return new("/subscriptions/" + a.subscription + "/resourceGroups/" + a.group + "/providers/" + kind + "/" + name)
}

const (
	linkCard    = "Microsoft.Network/networkInterfaces"
	linkAddress = "Microsoft.Network/publicIPAddresses"
	linkWall    = "Microsoft.Network/networkSecurityGroups"
	linkNetwork = "Microsoft.Network/virtualNetworks"
	linkDisk    = "Microsoft.Compute/disks"
)

var (
	unnamed = regexp.MustCompile(`[^a-z0-9]+`)
	aName   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,79}$`)
)

// maxName leaves room for what is added to it to call the parts of a server.
const maxName = 52

// named makes a name Azure takes out of any. A long one keeps a part drawn
// from the whole, so that two of them do not become the same.
func named(title string) string {
	name := strings.Trim(unnamed.ReplaceAllString(strings.ToLower(title), "-"), "-")
	if name == "" || name[0] < 'a' {
		name = strings.TrimSuffix("flui-"+name, "-")
	}
	if len(name) > maxName {
		name = strings.TrimRight(name[:maxName-9], "-") + "-" + hash(title, 8)
	}
	return name
}

// partName is how a part of a server is called. What it was made for is in it:
// an address can go to another server, and one with the old name come back.
func partName(server, role string, labels contract.Labels) string {
	return server + "-" + role + "-" + hash(labels[contract.LabelInstallation]+"\n"+labels[contract.LabelKey], 6)
}

// listed reads all the pages of a list. A resource group that is not there yet
// has nothing in it.
func listed[R, T any](ctx context.Context, pages *runtime.Pager[R], items func(R) []*T) ([]*T, error) {
	out := []*T{}
	for pages.More() {
		page, err := pages.NextPage(ctx)
		if err = said(err); has([]string{noGroup, notOn}, code(err)) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		for _, one := range items(page) {
			if one != nil {
				out = append(out, one)
			}
		}
	}
	return out, nil
}

func (a account) allServers(ctx context.Context) ([]*armcompute.VirtualMachine, error) {
	return listed(ctx, a.vms.NewListPager(a.group, nil), func(p armcompute.VirtualMachinesClientListResponse) []*armcompute.VirtualMachine { return p.Value })
}

// allVolumes leaves out the first disks of servers, which come and go with
// them.
func (a account) allVolumes(ctx context.Context) ([]*armcompute.Disk, error) {
	all, err := listed(ctx, a.disks.NewListByResourceGroupPager(a.group, nil), func(p armcompute.DisksClientListByResourceGroupResponse) []*armcompute.Disk { return p.Value })
	out := all[:0]
	for _, d := range all {
		if d.Properties == nil || d.Properties.OSType == nil {
			out = append(out, d)
		}
	}
	return out, err
}

func (a account) allCards(ctx context.Context) ([]*armnetwork.Interface, error) {
	return listed(ctx, a.cards.NewListPager(a.group, nil), func(p armnetwork.InterfacesClientListResponse) []*armnetwork.Interface { return p.Value })
}

func (a account) allAddresses(ctx context.Context) ([]*armnetwork.PublicIPAddress, error) {
	return listed(ctx, a.addresses.NewListPager(a.group, nil), func(p armnetwork.PublicIPAddressesClientListResponse) []*armnetwork.PublicIPAddress { return p.Value })
}

func (a account) allWalls(ctx context.Context) ([]*armnetwork.SecurityGroup, error) {
	return listed(ctx, a.walls.NewListPager(a.group, nil), func(p armnetwork.SecurityGroupsClientListResponse) []*armnetwork.SecurityGroup { return p.Value })
}

func (a account) allNetworks(ctx context.Context) ([]*armnetwork.VirtualNetwork, error) {
	return listed(ctx, a.networks.NewListPager(a.group, nil), func(p armnetwork.VirtualNetworksClientListResponse) []*armnetwork.VirtualNetwork { return p.Value })
}

// The ones below read one thing by its name.

func (a account) vm(ctx context.Context, name string) (*armcompute.VirtualMachine, error) {
	out, err := a.vms.Get(ctx, a.group, name, &armcompute.VirtualMachinesClientGetOptions{Expand: new(armcompute.InstanceViewTypesInstanceView)})
	return &out.VirtualMachine, said(err)
}

func (a account) disk(ctx context.Context, name string) (*armcompute.Disk, error) {
	out, err := a.disks.Get(ctx, a.group, name, nil)
	return &out.Disk, said(err)
}

func (a account) card(ctx context.Context, name string) (*armnetwork.Interface, error) {
	out, err := a.cards.Get(ctx, a.group, name, nil)
	return &out.Interface, said(err)
}

func (a account) address(ctx context.Context, name string) (*armnetwork.PublicIPAddress, error) {
	out, err := a.addresses.Get(ctx, a.group, name, nil)
	return &out.PublicIPAddress, said(err)
}

func (a account) wall(ctx context.Context, name string) (*armnetwork.SecurityGroup, error) {
	out, err := a.walls.Get(ctx, a.group, name, nil)
	return &out.SecurityGroup, said(err)
}

func (a account) network(ctx context.Context, name string) (*armnetwork.VirtualNetwork, error) {
	out, err := a.networks.Get(ctx, a.group, name, nil)
	return &out.VirtualNetwork, said(err)
}

// seen reads one thing as what Flui knows of it.
func seen[T any](get func(ctx context.Context, name string) (*T, error), of func(*T) thing, name string) func(ctx context.Context) (thing, error) {
	return func(ctx context.Context) (thing, error) {
		one, err := get(ctx, name)
		if err != nil {
			return thing{}, err
		}
		return of(one), nil
	}
}

// byRef finds one thing by its id. Another that took its name since is not it.
func byRef[T any](ctx context.Context, ref contract.Ref, what string, get func(ctx context.Context, name string) (*T, error), of func(*T) thing) (*T, error) {
	_, id := module.Split(ref)
	name, _, _ := strings.Cut(id, ":")
	if !aName.MatchString(name) {
		return nil, missing(what)
	}
	one, err := get(ctx, name)
	if protocol.Is(err, protocol.NotFound) || err == nil && !strings.EqualFold(of(one).id, id) {
		return nil, missing(what)
	}
	return one, err
}
