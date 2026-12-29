package fake

import (
	"context"
	"encoding/json"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

func readNetwork(ctx context.Context, c client, id string) (contract.Network, error) {
	o, err := c.get(ctx, networks, id)
	if err != nil {
		return contract.Network{}, err
	}
	n := contract.Network{Ref: contract.Ref{ID: o.ID, Location: o.text("location")}, Name: o.Name, Range: o.text("range"),
		Subnets: []contract.Subnet{}, Servers: []string{}, Labels: labelsOf(o)}
	parts, err := c.list(ctx, subnets)
	if err != nil {
		return n, err
	}
	for _, s := range parts {
		if s.text("network") == id {
			n.Subnets = append(n.Subnets, contract.Subnet{ID: s.ID, Range: s.text("range"), Location: s.text("location")})
		}
	}
	members, err := c.list(ctx, servers)
	for _, s := range members {
		if s.text("network") == id {
			n.Servers = append(n.Servers, s.ID)
		}
	}
	return n, err
}

func getNetwork(ctx context.Context, conn *protocol.Connection, p contract.RefParams) (contract.Network, error) {
	c, err := open(conn)
	if err != nil {
		return contract.Network{}, err
	}
	return readNetwork(ctx, c, p.Ref.ID)
}

func listNetworks(ctx context.Context, conn *protocol.Connection, p contract.ListParams) (contract.NetworksResult, error) {
	out := contract.NetworksResult{Networks: []contract.Network{}}
	c, err := open(conn)
	if err != nil {
		return out, err
	}
	found, err := c.list(ctx, networks)
	if err != nil {
		return out, err
	}
	for _, o := range matching(found, p.Labels) {
		n, err := readNetwork(ctx, c, o.ID)
		if err != nil {
			return out, err
		}
		out.Networks = append(out.Networks, n)
	}
	return out, nil
}

var addSubnet = one(func(ctx context.Context, c client, op *steps.Op[contract.ChangeSubnetParams, none]) (steps.Next, error) {
	s := op.Params.Subnet
	_, wait, err := create(ctx, c, op, contract.TypeSubnet, "subnet-"+s.Location, object{
		Props: map[string]any{"range": s.Range, "location": s.Location, "network": op.Params.Ref.ID}})
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	n, err := readNetwork(ctx, c, op.Params.Ref.ID)
	return steps.Finish(n), err
})

var deleteSubnet = one(func(ctx context.Context, c client, op *steps.Op[contract.ChangeSubnetParams, none]) (steps.Next, error) {
	parts, err := c.list(ctx, subnets)
	if err != nil {
		return steps.Next{}, err
	}
	for _, s := range parts {
		if s.text("network") == op.Params.Ref.ID && s.text("range") == op.Params.Subnet.Range {
			if err := c.remove(ctx, subnets, s.ID); err != nil && !protocol.Is(err, protocol.NotFound) {
				return steps.Next{}, err
			}
		}
	}
	n, err := readNetwork(ctx, c, op.Params.Ref.ID)
	return steps.Finish(n), err
})

func networkLink(join bool) protocol.Handler {
	return change(servers, func(p contract.ServerNetworkParams) contract.Ref { return p.Server },
		func(p contract.ServerNetworkParams) map[string]any {
			if !join {
				return map[string]any{"network": "", "privateIp": ""}
			}
			ip := "10.0.0.10"
			if p.Address != nil {
				ip = p.Address.IP
			}
			return map[string]any{"network": p.Ref.ID, "privateIp": ip}
		}, toServer)
}

func rulesText(rules []contract.Rule) string { b, _ := json.Marshal(rules); return string(b) }

func toFirewall(o object) contract.Firewall {
	f := contract.Firewall{Ref: contract.Ref{ID: o.ID}, Name: o.Name, Rules: []contract.Rule{}, Labels: labelsOf(o), Servers: []string{}}
	_ = json.Unmarshal([]byte(o.text("rules")), &f.Rules)
	return f
}

func listFirewalls(ctx context.Context, conn *protocol.Connection, p contract.ListParams) (contract.FirewallsResult, error) {
	found, err := all(ctx, conn, firewalls, p.Labels)
	return contract.FirewallsResult{Firewalls: convert(found, toFirewall)}, err
}

var createFirewall = one(func(ctx context.Context, c client, op *steps.Op[contract.CreateFirewallParams, none]) (steps.Next, error) {
	r, wait, err := create(ctx, c, op, contract.TypeFirewall, "main", object{Name: op.Params.Name, Labels: op.Params.Labels,
		Props: map[string]any{"rules": rulesText(op.Params.Rules)}})
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	return steps.Finish(contract.Firewall{Ref: r.Ref, Name: op.Params.Name, Rules: op.Params.Rules,
		Labels: op.Labels("main", op.Params.Labels), Servers: []string{}}), nil
})

var setRules = change(firewalls, func(p contract.SetRulesParams) contract.Ref { return p.Ref },
	func(p contract.SetRulesParams) map[string]any { return map[string]any{"rules": rulesText(p.Rules)} }, toFirewall)

func firewallLink(join bool) protocol.Handler {
	return one(func(ctx context.Context, c client, op *steps.Op[contract.FirewallServersParams, none]) (steps.Next, error) {
		value := ""
		if join {
			value = op.Params.Ref.ID
		}
		for _, s := range op.Params.Servers {
			if err := c.patch(ctx, servers, s.ID, object{Props: map[string]any{"firewall": value}}); err != nil {
				return steps.Next{}, err
			}
		}
		return steps.Finish(nil), nil
	})
}
