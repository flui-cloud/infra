package vultr

import (
	"context"
	"net/http"
	"net/netip"
	"strconv"

	"github.com/vultr/govultr/v3"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

const widest, narrowest = 8, 29

func (a account) vpc(ctx context.Context, id string) (*govultr.VPC, error) {
	return one(ctx, id, "network", a.VPC.Get)
}

// joined counts what is connected to a network, servers or not.
func (a account) joined(ctx context.Context, id string) (int, error) {
	found, err := every(ctx, func(ctx context.Context, o *govultr.ListOptions) ([]govultr.VPCAttachment, *govultr.Meta, *http.Response, error) {
		return a.VPC.ListAttachments(ctx, id, o)
	})
	return len(found), err
}

// toNetwork shows the network as its own single subnet: Vultr has no others.
func toNetwork(v *govultr.VPC, servers []govultr.Instance) contract.Network {
	name, labels := marked(v.Description)
	whole := v.V4Subnet + "/" + strconv.Itoa(v.V4SubnetMask)
	out := contract.Network{Ref: at(v.ID, v.Region), Name: name, Range: whole, Subnets: []contract.Subnet{{ID: v.ID, Range: whole, Location: v.Region}},
		Servers: []string{}, Labels: labels, CreatedAt: moment(v.DateCreated)}
	for _, i := range servers {
		if connected(i, v.ID) {
			out.Servers = append(out.Servers, i.ID)
		}
	}
	return out
}

func connected(i govultr.Instance, network string) bool {
	for _, v := range i.VPCs {
		if v.ID == network {
			return true
		}
	}
	return false
}

func listNetworks(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.NetworksResult, error) {
	out := contract.NetworksResult{Networks: []contract.Network{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	found, err := every(ctx, a.VPC.List)
	if err != nil {
		return out, err
	}
	servers, err := a.instances(ctx)
	for _, v := range found {
		if n := toNetwork(&v, servers); module.Has(n.Labels, p.Labels) {
			out.Networks = append(out.Networks, n)
		}
	}
	return out, err
}

func (a account) network(ctx context.Context, id string) (contract.Network, error) {
	v, err := a.vpc(ctx, id)
	if err != nil {
		return contract.Network{}, err
	}
	servers, err := a.instances(ctx)
	return toNetwork(v, servers), err
}

func getNetwork(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Network, error) {
	a, err := open(c)
	if err != nil {
		return contract.Network{}, err
	}
	_, id := module.Split(p.Ref)
	return a.network(ctx, id)
}

func cidr(field, text string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(text)
	if err != nil || !p.Addr().Is4() || p != p.Masked() || !p.Addr().IsPrivate() {
		return p, protocol.Invalid(field, "%q is not a private range of addresses like 10.0.0.0/16.", text)
	}
	if p.Bits() < widest || p.Bits() > narrowest {
		return p, protocol.Invalid(field, "Vultr takes ranges from /%d to /%d, and %s is not one.", widest, narrowest, text)
	}
	return p, nil
}

type wiring = steps.Op[contract.CreateNetworkParams, none]

// createNetwork makes a network over the whole range. A subnet asked for
// inside it is accepted and covered, because Vultr cannot divide a network.
var createNetwork = flow("make", map[string]action[contract.CreateNetworkParams, none]{
	"make": func(ctx context.Context, a account, op *wiring) (steps.Next, error) {
		p := &op.Params
		whole, err := cidr("range", p.Range)
		if err != nil {
			return steps.Next{}, err
		}
		if p.Name == "" {
			return steps.Next{}, protocol.Invalid("name", "The network needs a name.")
		}
		for _, s := range p.Subnets {
			if s.Location != "" && s.Location != p.Location {
				return steps.Next{}, protocol.Invalid("subnets", "A network of Vultr is in one region, and %s is not %s.", s.Location, p.Location)
			}
			if s.Range == "" {
				continue
			}
			part, err := cidr("subnets", s.Range)
			if err != nil {
				return steps.Next{}, err
			}
			if !whole.Contains(part.Addr()) || part.Bits() < whole.Bits() {
				return steps.Next{}, protocol.Invalid("subnets", "%s is not inside %s.", s.Range, p.Range)
			}
		}
		line, err := text(p.Name, op.Labels(mainRole, p.Labels))
		if err != nil {
			return steps.Next{}, err
		}
		_, wait, err := makeOnce(ctx, a, op, networkKind, mainRole, p.Name, func(ctx context.Context) (string, string, error) {
			v, err := asked(ctx, func(ctx context.Context) (*govultr.VPC, *http.Response, error) {
				return a.VPC.Create(ctx, &govultr.VPCReq{Region: p.Location, Description: line, V4Subnet: whole.Addr().String(), V4SubnetMask: whole.Bits()})
			})
			if err != nil {
				return "", "", err
			}
			return v.ID, v.Region, nil
		})
		if wait != nil || err != nil {
			return steps.OrWait(wait), err
		}
		return steps.Go("result"), nil
	},
	"result": func(ctx context.Context, a account, op *wiring) (steps.Next, error) {
		made := op.Resource(contract.TypeNetwork, mainRole)
		n, err := a.network(ctx, made.ID)
		return early(op, steps.Finish(n), err, made)
	},
})

// early turns "not found" into a wait while a new thing may not be shown yet.
func early[P, S any](op *steps.Op[P, S], next steps.Next, err error, made *contract.Resource) (steps.Next, error) {
	if protocol.Is(err, protocol.NotFound) && op.Young(made, settle) {
		return waiting("Waiting for Vultr to show what was made", "Vultr did not show what was made in time."), nil
	}
	return next, err
}

var deleteNetwork = deleting(networkKind, "network", func(ctx context.Context, a account, t thing) error {
	joined, err := a.joined(ctx, t.ID)
	if err == nil && joined > 0 {
		return protocol.Errorf(protocol.Conflict, "A server is still connected to the network.").After(2 * pace)
	}
	return err
})
