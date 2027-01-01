package openstack

import (
	"maps"
	"strings"
	"testing"

	"github.com/flui-cloud/infra/contract"
	cloud "github.com/flui-cloud/infra/openstack"
)

func outerNetwork(external, shared bool) cloud.NetworkInfo {
	n := cloud.NetworkInfo{}
	n.ID, n.Name, n.External, n.Shared = "n-1", "public", external, shared
	return n
}

func TestReach(t *testing.T) {
	zero, used := 0, 5
	all := map[string]bool{hasRouters: true, hasGroups: true, hasDescriptions: true, hasTags: true}
	but := func(missing ...string) map[string]bool {
		out := maps.Clone(all)
		for _, m := range missing {
			delete(out, m)
		}
		return out
	}
	none := func(kind string) map[string]cloud.Quota { return map[string]cloud.Quota{kind: {Limit: 0, Used: &zero}} }
	private := []cloud.SubnetInfo{}
	one := cloud.SubnetInfo{}
	one.NetworkID, one.CIDR = "n-1", "100.64.8.0/24"
	private = append(private, one)
	kept := one
	kept.CIDR, kept.ServiceTypes = "172.31.0.0/17", []string{"network:floatingip_agent_gateway"}
	for name, c := range map[string]struct {
		outer   cloud.NetworkInfo
		has     map[string]bool
		quotas  map[string]cloud.Quota
		subnets []cloud.SubnetInfo
		choice  string
		mode    string
		says    string
	}{
		"both ways":                    {outer: outerNetwork(true, true), has: all, mode: floating},
		"both ways, direct by choice":  {outer: outerNetwork(true, true), has: all, choice: direct, mode: direct},
		"not shared":                   {outer: outerNetwork(true, false), has: all, mode: floating},
		"not shared, direct by choice": {outer: outerNetwork(true, false), has: all, choice: direct, says: "does not let servers join"},
		"no routers":                   {outer: outerNetwork(true, true), has: but(hasRouters), mode: direct},
		"no routers, by choice":        {outer: outerNetwork(true, true), has: but(hasRouters), choice: floating, says: "has no routers"},
		"only tags":                    {outer: outerNetwork(true, true), has: but(hasDescriptions), mode: floating},
		"nothing to write on":          {outer: outerNetwork(true, true), has: but(hasDescriptions, hasTags), mode: direct},
		"no router allowed":            {outer: outerNetwork(true, true), has: all, quotas: none("router"), mode: direct},
		"no address allowed":           {outer: outerNetwork(true, true), has: all, quotas: none("floatingip"), mode: direct},
		"all routers used":             {outer: outerNetwork(true, true), has: all, quotas: map[string]cloud.Quota{"router": {Limit: 5, Used: &used}}, mode: floating},
		"no limit":                     {outer: outerNetwork(true, false), has: all, quotas: map[string]cloud.Quota{"router": {Limit: -1}}, mode: floating},
		"private and no routers":       {outer: outerNetwork(true, true), has: but(hasRouters), subnets: private, says: "are private ones"},
		"private ones of the routers":  {outer: outerNetwork(true, true), has: all, subnets: []cloud.SubnetInfo{kept}, choice: direct, mode: direct},
		"private":                      {outer: outerNetwork(true, true), has: all, subnets: private, mode: floating},
		"neither":                      {outer: outerNetwork(true, false), has: but(hasRouters), says: "cannot get a public address"},
	} {
		a := &account{addresses: c.choice}
		w, err := a.reach(site{region: "R", has: c.has, quotas: c.quotas, subnets: c.subnets, networks: []cloud.NetworkInfo{c.outer}})
		if w.mode != c.mode || (err == nil) != (c.says == "") || err != nil && !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %q %v", name, w.mode, err)
		}
	}
}

func TestPartsOfANetworkFitTheirLine(t *testing.T) {
	const id = "3f2b8c1e-8a55-4d52-9c0e-1a2b3c4d5e6f"
	name := "vnet-" + strings.Repeat("long-name", 6) + "-x"
	for _, role := range []string{mainRole, "subnet-100.100.100.0/24"} {
		l := contract.Labels{contract.LabelManagedBy: contract.ManagedByFlui, contract.LabelInstallation: id, contract.LabelKey: "network-" + strings.Repeat("a", 40), contract.LabelRole: role}
		want := maps.Clone(l)
		want[labelNetwork] = id
		for _, describes := range []bool{true, false} {
			for _, named := range []string{name, "flui-" + id} {
				written, err := bundleText{describes, named, id}.of(maps.Clone(l))
				if err != nil {
					t.Errorf("%s: %v", named, err)
					continue
				}
				if back, read := said(written.Name, written.Description, nil); back != named || !maps.Equal(read, want) {
					t.Errorf("%+v read as %q %v", written, back, read)
				}
			}
		}
	}
	if _, l := said("x", "", toTags(contract.Labels{"a": "b=c", "d": ""})); l["a"] != "b=c" || len(l) != 2 {
		t.Errorf("tags read as %v", l)
	}
}

func TestNameServers(t *testing.T) {
	on := func(network string, names ...string) cloud.SubnetInfo {
		s := cloud.SubnetInfo{}
		s.NetworkID, s.DNSNameservers = network, names
		return s
	}
	for want, subnets := range map[string][]cloud.SubnetInfo{
		"9.9.9.10 1.1.1.1":    {on("n-1"), on("mine", "10.0.0.2")},
		"192.0.2.1 192.0.2.2": {on("n-1", "192.0.2.1", "2001:db8::1"), on("n-1", "192.0.2.1", "192.0.2.2")},
	} {
		s := site{networks: []cloud.NetworkInfo{outerNetwork(true, true)}, subnets: subnets}
		if got := strings.Join(s.nameServers(), " "); got != want {
			t.Errorf("%s instead of %s", got, want)
		}
	}
}
