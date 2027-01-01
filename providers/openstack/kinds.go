package openstack

import (
	"cmp"

	"github.com/flui-cloud/infra/contract"
	cloud "github.com/flui-cloud/infra/openstack"
)

// kept reads a thing of the cloud: the labels on it, and what it is to Flui.
type kept[T any] func(one T, region string) (contract.Labels, *contract.Resource)

func ofServer(o cloud.Server, region string) (contract.Labels, *contract.Resource) {
	r := resource(contract.TypeServer, region, o.ID, o.Name, o.Metadata)
	r.CreatedAt = o.Created
	return o.Metadata, r
}

func ofVolume(v cloud.Volume, region string) (contract.Labels, *contract.Resource) {
	r := resource(contract.TypeVolume, region, v.ID, v.Name, v.Metadata)
	r.CreatedAt = v.CreatedAt
	return v.Metadata, r
}

func ofAddress(one cloud.Address, region string) (contract.Labels, *contract.Resource) {
	_, l := said("", one.Description, one.Tags)
	return l, resource(contract.TypeAddress, region, one.ID, one.FloatingIP, l)
}

func ofNetwork(n cloud.NetworkInfo, region string) (contract.Labels, *contract.Resource) {
	name, l := said(n.Name, n.Description, n.Tags)
	return l, resource(contract.TypeNetwork, region, n.ID, name, l)
}

func ofSubnet(n cloud.SubnetInfo, region string) (contract.Labels, *contract.Resource) {
	name, l := said(n.Name, n.Description, n.Tags)
	r := resource(contract.TypeSubnet, region, n.ID, name, l)
	r.Role = cmp.Or(r.Role, subnetRole(n.CIDR))
	return l, r
}

func ofRouter(r cloud.Router, region string) (contract.Labels, *contract.Resource) {
	name, l := said(r.Name, r.Description, r.Tags)
	return l, resource(contract.TypeGateway, region, r.ID, name, l)
}

func ofGroup(g cloud.Group, region string) (contract.Labels, *contract.Resource) {
	name, l := said(g.Name, g.Description, g.Tags)
	return l, resource(contract.TypeFirewall, region, g.ID, name, l)
}

// made is a thing that was just asked for.
func made[T any](one T, err error, region string, read kept[T]) (*contract.Resource, error) {
	if err != nil {
		return nil, err
	}
	_, r := read(one, region)
	return r, nil
}
