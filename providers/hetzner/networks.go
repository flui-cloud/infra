package hetzner

import (
	"context"
	"slices"

	"github.com/hetznercloud/hcloud-go/v2/hcloud"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

// A network is in no location: its subnets are, each in a group of them.
func saidNetwork(n *hcloud.Network) contract.Network {
	out := contract.Network{Ref: contract.Ref{ID: id(n.ID)}, Name: n.Name, Range: network(n.IPRange), Subnets: []contract.Subnet{},
		Servers: []string{}, Labels: labels(n.Labels), CreatedAt: moment(n.Created)}
	for _, s := range n.Subnets {
		out.Subnets = append(out.Subnets, contract.Subnet{Range: network(s.IPRange), Location: string(s.NetworkZone), Gateway: address(s.Gateway)})
	}
	for _, s := range n.Servers {
		out.Servers = append(out.Servers, id(s.ID))
	}
	return out
}

func allNetworks(ctx context.Context, h *hcloud.Client, labels contract.Labels) ([]*hcloud.Network, error) {
	found, err := h.Network.AllWithOpts(ctx, hcloud.NetworkListOpts{ListOpts: chosen(labels)})
	return all(ctx, found, err)
}

func listNetworks(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.NetworksResult, error) {
	out := contract.NetworksResult{Networks: []contract.Network{}}
	h, err := open(c)
	if err != nil {
		return out, err
	}
	found, err := allNetworks(ctx, h, p.Labels)
	for _, n := range found {
		out.Networks = append(out.Networks, saidNetwork(n))
	}
	return out, err
}

func getNetwork(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Network, error) {
	h, err := open(c)
	if err != nil {
		return contract.Network{}, err
	}
	n, err := one(ctx, p.Ref, h.Network.GetByID)
	if err != nil {
		return contract.Network{}, err
	}
	return saidNetwork(n), nil
}

func saidRule(r hcloud.FirewallRule) contract.Rule {
	out := contract.Rule{Direction: string(r.Direction), Protocol: string(r.Protocol), Peers: []string{}}
	from := r.SourceIPs
	if r.Direction == hcloud.FirewallRuleDirectionOut {
		from = r.DestinationIPs
	}
	for _, n := range from {
		out.Peers = append(out.Peers, network(&n))
	}
	if r.Description != nil {
		out.Description = *r.Description
	}
	if r.Port != nil {
		out.Port = *r.Port
	}
	return out
}

func saidFirewall(f *hcloud.Firewall) contract.Firewall {
	out := contract.Firewall{Ref: contract.Ref{ID: id(f.ID)}, Name: f.Name, Rules: []contract.Rule{}, Labels: labels(f.Labels), Servers: []string{}}
	for _, r := range f.Rules {
		out.Rules = append(out.Rules, saidRule(r))
	}
	for _, t := range f.AppliedTo {
		// A rule by label carries the servers it covers.
		for _, one := range append([]hcloud.FirewallResource{t}, t.AppliedToResources...) {
			if one.Server != nil && !slices.Contains(out.Servers, id(one.Server.ID)) {
				out.Servers = append(out.Servers, id(one.Server.ID))
			}
		}
	}
	return out
}

func allFirewalls(ctx context.Context, h *hcloud.Client, labels contract.Labels) ([]*hcloud.Firewall, error) {
	found, err := h.Firewall.AllWithOpts(ctx, hcloud.FirewallListOpts{ListOpts: chosen(labels)})
	return all(ctx, found, err)
}

func listFirewalls(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.FirewallsResult, error) {
	out := contract.FirewallsResult{Firewalls: []contract.Firewall{}}
	h, err := open(c)
	if err != nil {
		return out, err
	}
	found, err := allFirewalls(ctx, h, p.Labels)
	for _, f := range found {
		out.Firewalls = append(out.Firewalls, saidFirewall(f))
	}
	return out, err
}

func getFirewall(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Firewall, error) {
	h, err := open(c)
	if err != nil {
		return contract.Firewall{}, err
	}
	f, err := one(ctx, p.Ref, h.Firewall.GetByID)
	if err != nil {
		return contract.Firewall{}, err
	}
	return saidFirewall(f), nil
}
