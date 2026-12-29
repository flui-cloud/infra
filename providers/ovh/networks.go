package ovh

import (
	"context"
	"net/netip"
	"slices"
	"strings"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/openstack"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

type networkState struct {
	Region string `json:"region,omitempty"`
	Subnet int    `json:"subnet,omitempty"`
}

type networking = steps.Op[contract.CreateNetworkParams, networkState]

var createNetwork = flow("network", map[string]action[contract.CreateNetworkParams, networkState]{
	"network": func(ctx context.Context, s *openstack.Session, op *networking) (steps.Next, error) {
		p := op.Params
		if p.Name == "" {
			return steps.Next{}, protocol.Invalid("name", "The network needs a name.")
		}
		for _, r := range ranges(p) {
			if err := cidr(r); err != nil {
				return steps.Next{}, err
			}
		}
		if op.State.Region == "" {
			region, err := resolve(s, p.Location)
			if err != nil {
				return steps.Next{}, err
			}
			op.State.Region = region
		}
		region, name := op.State.Region, mark(p.Name, op.Installation, op.Key)
		_, wait, err := op.Create(ctx, steps.Creation{
			Type: contract.TypeNetwork, Role: mainRole, Settle: settle,
			Find: func(ctx context.Context) (*contract.Resource, error) {
				all, err := s.Networks(ctx, region)
				if err != nil {
					return nil, err
				}
				for _, n := range all {
					if owned(n.Name, op.Installation, op.Key) {
						return networkResource(n, region, op.Key), nil
					}
				}
				for _, n := range all {
					if !n.External && plain(n.Name) == p.Name {
						return nil, taken(p.Name)
					}
				}
				return nil, nil
			},
			Create: func(ctx context.Context) (*contract.Resource, error) {
				n, err := s.CreateNetwork(ctx, region, name)
				if err != nil {
					return nil, err
				}
				return networkResource(n, region, op.Key), nil
			},
		})
		if wait != nil || err != nil {
			return steps.OrWait(wait), err
		}
		return steps.Go("labels"), nil
	},
	"labels": func(ctx context.Context, s *openstack.Session, op *networking) (steps.Next, error) {
		r := op.Resource(contract.TypeNetwork, mainRole)
		err := s.TagNetwork(ctx, op.State.Region, r.ID, tags(op.Labels(mainRole, op.Params.Labels)))
		if protocol.Is(err, protocol.NotFound) && op.Young(r, settle) {
			return steps.Wait(pace, patient, "Waiting for the network", nil), nil
		}
		if err != nil {
			return steps.Next{}, err
		}
		return steps.Go("subnets"), nil
	},
	"subnets": func(ctx context.Context, s *openstack.Session, op *networking) (steps.Next, error) {
		network, all := op.Resource(contract.TypeNetwork, mainRole).ID, ranges(op.Params)
		if op.State.Subnet >= len(all) {
			n, err := s.NetworkByID(ctx, op.State.Region, network)
			if err != nil {
				return steps.Next{}, err
			}
			out, err := fullNetwork(ctx, s, op.State.Region, n)
			return steps.Finish(out), err
		}
		wait, err := makeSubnet(ctx, s, op, op.State.Region, network, op.Params.Name, all[op.State.Subnet])
		if wait != nil || err != nil {
			return steps.OrWait(wait), err
		}
		op.State.Subnet++
		return steps.Go("subnets"), nil
	},
})

// ranges are the subnets to make. One without a range of its own takes the
// network's: OVHcloud does not choose for it.
func ranges(p contract.CreateNetworkParams) []string {
	out := []string{}
	for _, s := range p.Subnets {
		r := s.Range
		if r == "" {
			r = p.Range
		}
		out = append(out, r)
	}
	if len(out) == 0 {
		out = append(out, p.Range)
	}
	return out
}

func cidr(text string) error {
	if p, err := netip.ParsePrefix(text); err != nil || !p.Addr().Is4() || p != p.Masked() {
		return protocol.Invalid("range", "%q is not a network range.", text)
	}
	return nil
}

func tags(l contract.Labels) []string {
	out := make([]string, 0, len(l))
	for k, v := range l {
		out = append(out, k+"="+v)
	}
	slices.Sort(out)
	return out
}

func fromTags(list []string) contract.Labels {
	out := contract.Labels{}
	for _, t := range list {
		if k, v, ok := strings.Cut(t, "="); ok && k != "" {
			out[k] = v
		}
	}
	return out
}

// networkResource knows the key from the labels, or from whoever looked for it
// when the labels never arrived.
func networkResource(n openstack.NetworkInfo, region, key string) *contract.Resource {
	if k := fromTags(n.Tags)[contract.LabelKey]; k != "" {
		key = k
	}
	return &contract.Resource{Ref: contract.Ref{ID: n.ID, Location: region}, Type: contract.TypeNetwork, Role: mainRole, Key: key, Name: plain(n.Name)}
}

func subnetRole(cidr string) string { return "subnet-" + cidr }

func subnetResource(n openstack.SubnetInfo, region, key string) *contract.Resource {
	return &contract.Resource{Ref: contract.Ref{ID: n.ID, Location: region}, Type: contract.TypeSubnet, Role: subnetRole(n.CIDR), Key: key, Name: plain(n.Name)}
}

func makeSubnet[P, S any](ctx context.Context, s *openstack.Session, op *steps.Op[P, S], region, network, name, cidr string) (*steps.Next, error) {
	_, wait, err := op.Create(ctx, steps.Creation{
		Type: contract.TypeSubnet, Role: subnetRole(cidr), Settle: settle,
		Find: func(ctx context.Context) (*contract.Resource, error) {
			all, err := s.Subnets(ctx, region)
			if err != nil {
				return nil, err
			}
			for _, n := range all {
				if n.NetworkID == network && n.CIDR == cidr {
					return subnetResource(n, region, op.Key), nil
				}
			}
			return nil, nil
		},
		Create: func(ctx context.Context) (*contract.Resource, error) {
			n, err := s.CreateSubnet(ctx, region, network, mark(name, op.Installation, op.Key), cidr)
			if err != nil {
				return nil, err
			}
			return subnetResource(n, region, op.Key), nil
		},
	})
	return wait, err
}

func toNetwork(n openstack.NetworkInfo, region string, subnets []openstack.SubnetInfo, ports []openstack.Port) contract.Network {
	out := contract.Network{Ref: contract.Ref{ID: n.ID, Location: region}, Name: plain(n.Name), Subnets: []contract.Subnet{}, Servers: []string{}, Labels: fromTags(n.Tags)}
	for _, one := range subnets {
		if one.NetworkID == n.ID {
			out.Subnets = append(out.Subnets, contract.Subnet{ID: one.ID, Range: one.CIDR, Location: region, Gateway: one.GatewayIP})
		}
	}
	if len(out.Subnets) > 0 {
		out.Range = out.Subnets[0].Range
	}
	for _, p := range ports {
		// The network's own services have ports too, with no server behind them.
		if p.NetworkID == n.ID && p.DeviceID != "" && strings.HasPrefix(p.DeviceOwner, "compute:") && !slices.Contains(out.Servers, p.DeviceID) {
			out.Servers = append(out.Servers, p.DeviceID)
		}
	}
	return out
}

func fullNetwork(ctx context.Context, s *openstack.Session, region string, n openstack.NetworkInfo) (contract.Network, error) {
	subnets, err := s.Subnets(ctx, region)
	if err != nil {
		return contract.Network{}, err
	}
	ports, err := s.Ports(ctx, region)
	return toNetwork(n, region, subnets, ports), err
}

func listNetworks(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.NetworksResult, error) {
	out := contract.NetworksResult{Networks: []contract.Network{}}
	s, err := open(ctx, c)
	if err != nil {
		return out, err
	}
	found, err := module.Everywhere(ctx, s.Regions(openstack.Network), func(ctx context.Context, region string) ([]contract.Network, error) {
		all, err := s.Networks(ctx, region)
		if err != nil {
			return nil, err
		}
		all = slices.DeleteFunc(all, func(n openstack.NetworkInfo) bool {
			return n.Shared || n.External || !module.Has(fromTags(n.Tags), p.Labels)
		})
		if len(all) == 0 {
			return nil, nil
		}
		subnets, err := s.Subnets(ctx, region)
		if err != nil {
			return nil, err
		}
		ports, err := s.Ports(ctx, region)
		list := make([]contract.Network, 0, len(all))
		for _, n := range all {
			list = append(list, toNetwork(n, region, subnets, ports))
		}
		return list, err
	})
	if err != nil {
		return out, err
	}
	out.Networks = append(out.Networks, slices.Concat(found...)...)
	return out, nil
}

func whereIsNetwork(ctx context.Context, s *openstack.Session, ref contract.Ref) (openstack.NetworkInfo, string, error) {
	region, id := module.Split(ref)
	return module.Locate(ctx, module.Search(s.Regions(openstack.Network), region), func(ctx context.Context, region string) (openstack.NetworkInfo, error) {
		return s.NetworkByID(ctx, region, id)
	})
}

func theNetwork(ctx context.Context, s *openstack.Session, ref contract.Ref) (openstack.NetworkInfo, string, error) {
	n, region, err := whereIsNetwork(ctx, s, ref)
	if err == nil && region == "" {
		err = missing("network")
	}
	return n, region, err
}

func getNetwork(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Network, error) {
	s, err := open(ctx, c)
	if err != nil {
		return contract.Network{}, err
	}
	n, region, err := theNetwork(ctx, s, p.Ref)
	if err != nil {
		return contract.Network{}, err
	}
	return fullNetwork(ctx, s, region, n)
}

// deleteNetwork takes the subnets with it, one per call. OVHcloud refuses while
// a server is connected.
var deleteNetwork = flow("do", map[string]action[contract.RefParams, none]{
	"do": func(ctx context.Context, s *openstack.Session, op *steps.Op[contract.RefParams, none]) (steps.Next, error) {
		n, region, err := whereIsNetwork(ctx, s, op.Params.Ref)
		if err != nil {
			return steps.Next{}, err
		}
		if region == "" {
			return steps.Finish(nil), nil
		}
		return steps.Wait(pace, patient, "Deleting the network", tooSlow("The network was not deleted in time.")), emptyNetwork(ctx, s, region, n)
	},
})

// emptyNetwork deletes a network once nothing is left in it. Its subnets go
// first and in calls of their own.
func emptyNetwork(ctx context.Context, s *openstack.Session, region string, n openstack.NetworkInfo) error {
	subnets, err := s.Subnets(ctx, region)
	if err != nil {
		return err
	}
	ports, err := s.Ports(ctx, region)
	if err != nil {
		return err
	}
	if len(toNetwork(n, region, nil, ports).Servers) > 0 {
		return protocol.Errorf(protocol.Conflict, "A server is still connected to the network.").After(2 * pace)
	}
	for _, one := range subnets {
		if one.NetworkID == n.ID {
			return module.Gone(s.DeleteSubnet(ctx, region, one.ID))
		}
	}
	return module.Gone(s.DeleteNetwork(ctx, region, n.ID))
}

var addSubnet = flow("do", map[string]action[contract.ChangeSubnetParams, none]{
	"do": func(ctx context.Context, s *openstack.Session, op *steps.Op[contract.ChangeSubnetParams, none]) (steps.Next, error) {
		if err := cidr(op.Params.Subnet.Range); err != nil {
			return steps.Next{}, err
		}
		n, region, err := theNetwork(ctx, s, op.Params.Ref)
		if err != nil {
			return steps.Next{}, err
		}
		wait, err := makeSubnet(ctx, s, op, region, n.ID, plain(n.Name), op.Params.Subnet.Range)
		if wait != nil || err != nil {
			return steps.OrWait(wait), err
		}
		out, err := fullNetwork(ctx, s, region, n)
		return steps.Finish(out), err
	},
})

var deleteSubnet = flow("do", map[string]action[contract.ChangeSubnetParams, none]{
	"do": func(ctx context.Context, s *openstack.Session, op *steps.Op[contract.ChangeSubnetParams, none]) (steps.Next, error) {
		n, region, err := theNetwork(ctx, s, op.Params.Ref)
		if err != nil {
			return steps.Next{}, err
		}
		subnets, err := s.Subnets(ctx, region)
		if err != nil {
			return steps.Next{}, err
		}
		for _, one := range subnets {
			if one.NetworkID == n.ID && one.CIDR == op.Params.Subnet.Range {
				if err := module.Gone(s.DeleteSubnet(ctx, region, one.ID)); err != nil {
					return steps.Next{}, err
				}
			}
		}
		out, err := fullNetwork(ctx, s, region, n)
		return steps.Finish(out), err
	},
})

type joinState struct {
	After int64 `json:"after,omitempty"`
}

func leave(ctx context.Context, s *openstack.Session, region, server, network string) error {
	there, err := s.Interfaces(ctx, region, server)
	if err != nil {
		return err
	}
	for _, i := range there {
		if i.NetID != network {
			continue
		}
		if err := module.Gone(s.DetachInterface(ctx, region, server, i.PortID)); err != nil {
			return err
		}
	}
	return nil
}

func inNetwork(s contract.Server, ref contract.Ref) bool {
	_, network := module.Split(ref)
	return slices.ContainsFunc(s.Addresses.Private, func(a contract.PrivateAddress) bool { return a.Network == network })
}

func link(connect bool) protocol.Handler {
	return flow("do", map[string]action[contract.ServerNetworkParams, joinState]{
		"do": func(ctx context.Context, s *openstack.Session, op *steps.Op[contract.ServerNetworkParams, joinState]) (steps.Next, error) {
			n, region, err := theNetwork(ctx, s, op.Params.Ref)
			if err != nil {
				return steps.Next{}, err
			}
			_, server := module.Split(op.Params.Server)
			if !connect {
				return steps.Go("read"), leave(ctx, s, region, server, n.ID)
			}
			wait, err := join(ctx, s, op.Attempt, &op.State.After, region, server, n.ID)
			if wait != nil || err != nil {
				return steps.OrWait(wait), err
			}
			return steps.Go("read"), nil
		},
		"read": func(ctx context.Context, s *openstack.Session, op *steps.Op[contract.ServerNetworkParams, joinState]) (steps.Next, error) {
			region, _ := module.Split(op.Params.Ref)
			_, server := module.Split(op.Params.Server)
			o, region, err := whereIsServer(ctx, s, contract.Ref{ID: server, Location: region})
			if err != nil {
				return steps.Next{}, err
			}
			if region == "" {
				return steps.Next{}, missing("server")
			}
			out, err := describe(ctx, s, region, o)
			if err != nil {
				return steps.Next{}, err
			}
			if inNetwork(out, op.Params.Ref) != connect {
				return steps.Wait(pace, patient, "Waiting for the private network", tooSlow("The private network did not change in time.")), nil
			}
			return steps.Finish(out), nil
		},
	})
}
