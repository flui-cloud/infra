package hetzner

import (
	"context"
	"slices"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

type network struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Range   string `json:"ip_range"`
	Subnets []struct {
		Range   string `json:"ip_range"`
		Zone    string `json:"network_zone"`
		Gateway string `json:"gateway"`
	} `json:"subnets"`
	Servers []int64         `json:"servers"`
	Labels  contract.Labels `json:"labels"`
	Created *time.Time      `json:"created"`
}

// A network is in no location: its subnets are, each in a group of them.
func (n network) said() contract.Network {
	out := contract.Network{Ref: contract.Ref{ID: id(n.ID)}, Name: n.Name, Range: n.Range, Subnets: []contract.Subnet{},
		Servers: []string{}, Labels: labels(n.Labels), CreatedAt: n.Created}
	for _, s := range n.Subnets {
		out.Subnets = append(out.Subnets, contract.Subnet{Range: s.Range, Location: s.Zone, Gateway: s.Gateway})
	}
	for _, s := range n.Servers {
		out.Servers = append(out.Servers, id(s))
	}
	return out
}

func listNetworks(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.NetworksResult, error) {
	out := contract.NetworksResult{Networks: []contract.Network{}}
	h, err := open(c)
	if err != nil {
		return out, err
	}
	found, err := all[network](ctx, h, "/networks", "networks", selector(p.Labels))
	for _, n := range found {
		out.Networks = append(out.Networks, n.said())
	}
	return out, err
}

func getNetwork(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Network, error) {
	h, err := open(c)
	if err != nil {
		return contract.Network{}, err
	}
	n, err := one[network](ctx, h, "/networks", "network", p.Ref)
	if err != nil {
		return contract.Network{}, err
	}
	return n.said(), nil
}

type target struct {
	Type   string `json:"type"`
	Server *struct {
		ID int64 `json:"id"`
	} `json:"server"`
	// Matched are the servers a rule by label covers.
	Matched []target `json:"applied_to_resources"`
}

type rule struct {
	Description  *string  `json:"description"`
	Direction    string   `json:"direction"`
	Protocol     string   `json:"protocol"`
	Port         *string  `json:"port"`
	Sources      []string `json:"source_ips"`
	Destinations []string `json:"destination_ips"`
}

func (r rule) said() contract.Rule {
	out := contract.Rule{Direction: r.Direction, Protocol: r.Protocol, Peers: []string{}}
	from := r.Sources
	if r.Direction == "out" {
		from = r.Destinations
	}
	out.Peers = append(out.Peers, from...)
	if r.Description != nil {
		out.Description = *r.Description
	}
	if r.Port != nil {
		out.Port = *r.Port
	}
	return out
}

type firewall struct {
	ID        int64           `json:"id"`
	Name      string          `json:"name"`
	Rules     []rule          `json:"rules"`
	Labels    contract.Labels `json:"labels"`
	AppliedTo []target        `json:"applied_to"`
	Created   *time.Time      `json:"created"`
}

func (f firewall) said() contract.Firewall {
	out := contract.Firewall{Ref: contract.Ref{ID: id(f.ID)}, Name: f.Name, Rules: []contract.Rule{}, Labels: labels(f.Labels), Servers: []string{}}
	for _, r := range f.Rules {
		out.Rules = append(out.Rules, r.said())
	}
	for _, t := range f.AppliedTo {
		for _, one := range append([]target{t}, t.Matched...) {
			if one.Server != nil && !slices.Contains(out.Servers, id(one.Server.ID)) {
				out.Servers = append(out.Servers, id(one.Server.ID))
			}
		}
	}
	return out
}

func listFirewalls(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.FirewallsResult, error) {
	out := contract.FirewallsResult{Firewalls: []contract.Firewall{}}
	h, err := open(c)
	if err != nil {
		return out, err
	}
	found, err := all[firewall](ctx, h, "/firewalls", "firewalls", selector(p.Labels))
	for _, f := range found {
		out.Firewalls = append(out.Firewalls, f.said())
	}
	return out, err
}

func getFirewall(ctx context.Context, c *protocol.Connection, p contract.RefParams) (contract.Firewall, error) {
	h, err := open(c)
	if err != nil {
		return contract.Firewall{}, err
	}
	f, err := one[firewall](ctx, h, "/firewalls", "firewall", p.Ref)
	if err != nil {
		return contract.Firewall{}, err
	}
	return f.said(), nil
}
