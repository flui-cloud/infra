package fakeopenstack

import (
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
)

const (
	AppID     = "app-credential-1"
	AppSecret = "fake-app-secret-9876543210"
	// Standing is the id of a network that is there from the start, as the
	// module itself makes one.
	Standing = "networks-standing"
	// Outer is the id of the usual public network.
	Outer = "networks-public"
	// Zone is where every server of a region is.
	Zone = "nova"
)

// Outside is a network the cloud shares with its projects.
type Outside struct {
	ID, Name string
	// Inner is a network that is not marked as external.
	Inner, Shared bool
	// Range is 203.0.113.0/24 when it is empty.
	Range string
}

// Options is how a cloud differs from the usual one: with routers, floating
// addresses, security groups, volumes and one public network that servers cannot
// join themselves.
type Options struct {
	Regions []string
	Roles   []string
	// Projects are the names of the other ones the user belongs to.
	Projects []string
	Ends     *time.Time
	// Expired refuses every sign-in.
	Expired bool
	// Clear puts an address without encryption in the catalogue.
	Clear bool
	// Internal offers only the addresses for who is inside.
	Internal bool
	// Storage is the type of the block storage service. Write none for a cloud
	// without one.
	Storage string
	// Outsides are the networks of the cloud.
	Outsides []Outside
	// Lacks are the extensions this cloud does not have.
	Lacks []string
	// Quotas are limits of the network service.
	Quotas map[string]int
	// QuotaStatus answers the quotas with an error, and PlainQuotas tells only
	// the limits.
	QuotaStatus int
	PlainQuotas bool
	// Free is how many public addresses are left. Below one is none, and nil is
	// more than enough.
	Free *int
	// OpenDefault is a default group that lets everything in.
	OpenDefault bool
	// Unguarded networks have no port security.
	Unguarded bool
	// Forgetful leaves out the groups asked for with a server.
	Forgetful bool
	Images    []M
	Flavors   []M
	// Old is a compute service that does not know version 2.61.
	Old bool
	// Offline volumes only grow when they are free.
	Offline bool
	// Zones are those of the volumes.
	Zones []string
	// Spice is the console this cloud has instead of the usual one.
	Spice bool
	// Limits replaces what the compute service says.
	Limits M
	// Keeps puts a deleted server aside, until somebody insists.
	Keeps bool
	// Alone leaves out the standing network.
	Alone bool
}

// Generic is a cloud like most are, with what Options says is different.
func Generic(o Options) *Cloud {
	if o.Regions == nil {
		o.Regions = []string{"RegionOne"}
	}
	if o.Roles == nil {
		o.Roles = []string{"member", "reader"}
	}
	if o.Storage == "" {
		o.Storage = "block-storage"
	}
	if o.Outsides == nil {
		o.Outsides = []Outside{{ID: Outer, Name: "public"}}
	}
	if o.Images == nil {
		o.Images = plainImages
	}
	if o.Flavors == nil {
		o.Flavors = plainFlavors
	}
	if o.Zones == nil {
		o.Zones = []string{Zone}
	}
	c := &Cloud{mux: http.NewServeMux(), token: 1, generic: &o}
	c.entrance()
	const compute, network, volume, image = "/{region}/compute/v2.1", "/{region}/network/v2.0", "/{region}/volume/v3/" + Project, "/{region}/image/v2"
	c.instances(compute)
	c.keypairs(compute)
	c.cards(compute)
	c.reads(network)
	c.outerNetworks(network)
	if c.has("router") {
		c.routers(network)
		c.floating(network)
	}
	if c.has("security-group") {
		c.groups(network)
	}
	c.blockStorage(compute, volume)
	c.read(image+"/images", func(*http.Request) (int, any) { return 200, M{"images": o.Images} })
	for _, r := range o.Regions {
		c.found(r)
	}
	if !o.Alone {
		c.stand(o.Regions[0])
	}
	return c
}

func (c *Cloud) has(extension string) bool { return !slices.Contains(c.generic.Lacks, extension) }

// found is what a region has before anybody asks for something.
func (c *Cloud) found(region string) {
	for _, n := range c.generic.Outsides {
		t := c.add("networks", region, n.Name, M{"router:external": !n.Inner, "shared": n.Shared, "tenant_id": "cloud", "port_security_enabled": !c.generic.Unguarded})
		t.standing = true
		t.named(n.ID)
		if n.Range == "" {
			n.Range = "203.0.113.0/24"
		}
		s := c.add("subnets", region, n.Name+"-v4", M{"network_id": t.id, "cidr": n.Range, "gateway_ip": nil, "tenant_id": "cloud"})
		s.standing = true
		s.hidden = !n.Shared
	}
	if !c.has("security-group") {
		return
	}
	d := c.add("security-groups", region, "default", M{"description": "Default security group", "tenant_id": Project, "project_id": Project})
	d.standing = true
	from := any(d.id)
	if c.generic.OpenDefault {
		from = nil
	}
	c.rule(d, M{"direction": "ingress", "ethertype": "IPv4", "remote_group_id": from})
	c.rule(d, M{"direction": "egress", "ethertype": "IPv4"})
	c.rule(d, M{"direction": "egress", "ethertype": "IPv6"})
}

// stand makes the network a server can go on, with everything the module makes
// for one.
func (c *Cloud) stand(region string) {
	keep := func(kind, role, name, network string, describes bool, body M) *thing {
		l := contract.Labels{contract.LabelManagedBy: contract.ManagedByFlui, contract.LabelInstallation: "installation-standing", contract.LabelKey: "key-standing", contract.LabelRole: role}
		if network != "" {
			l["flui-network"] = network
		}
		line, err := module.Marked(name, l, 255)
		if err != nil {
			panic(err)
		}
		if describes {
			body["description"] = line
		} else {
			name = line
		}
		body["tenant_id"], body["project_id"] = Project, Project
		t := c.add(kind, region, name, body)
		t.standing = true
		return t
	}
	describes := c.has("standard-attr-description")
	n := keep("networks", "main", "standing", "", describes, M{"router:external": false, "shared": false, "port_security_enabled": !c.generic.Unguarded})
	n.named(Standing)
	outer := c.generic.Outsides[0]
	behind := c.has("router") && !outer.Inner && !outer.Shared
	gateway := any(nil)
	if behind {
		gateway = "10.9.1.1"
	}
	s := keep("subnets", "subnet-10.9.1.0/24", "standing", n.id, describes, M{"network_id": n.id, "cidr": "10.9.1.0/24", "gateway_ip": gateway, "enable_dhcp": true, "ip_version": 4.0, "dns_nameservers": []string{"9.9.9.10", "1.1.1.1"}})
	if c.has("security-group") && !c.over(region, "security_group") {
		g := keep("security-groups", "main", "flui-"+n.id, n.id, true, M{})
		for _, way := range [][2]string{{"egress", "IPv4"}, {"egress", "IPv6"}, {"ingress", "IPv4"}, {"ingress", "IPv6"}} {
			c.rule(g, M{"direction": way[0], "ethertype": way[1]})
		}
	}
	if behind {
		c.link(keep("routers", "main", "standing", n.id, describes, M{"external_gateway_info": M{"network_id": outer.ID}}), s)
	}
}

// named gives a thing an id that tests know.
func (t *thing) named(id string) { t.id, t.body["id"] = id, id }

// counted says whether a thing is one the module answers for. What belongs to
// something else is not, until that is gone: then it was left behind.
func (c *Cloud) counted(t *thing) bool {
	switch {
	case t.standing || t.kind == "keypairs":
		return false
	case t.kind == "ports":
		return !slices.ContainsFunc(c.things, func(o *thing) bool { return o.id == t.body["device_id"] || o.id == t.body["network_id"] })
	}
	return true
}

func (c *Cloud) byID(kind string, id any) *thing {
	for _, t := range c.things {
		if t.kind == kind && t.id == id {
			return t
		}
	}
	return nil
}

// Forget takes something away behind the module's back, as a person would in
// the dashboard.
func (c *Cloud) Forget(kind, id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if kind == "servers" {
		c.gone(c.byID(kind, id))
		return
	}
	c.drop(c.byID(kind, id))
}

// Put adds something somebody else made.
func (c *Cloud) Put(kind, region, name string, body M) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := c.add(kind, region, name, body)
	t.standing = true
	return t.id
}

// deny answers as the network service does.
func deny(status int, kind, format string, args ...any) (int, any) {
	return status, M{"NeutronError": M{"type": kind, "message": fmt.Sprintf(format, args...), "detail": ""}}
}

func missing(what string, id any) (int, any) {
	return deny(404, what+"NotFound", "%s %v could not be found.", what, id)
}

// Set changes something behind the module's back.
func (c *Cloud) Set(kind, id, key string, value any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.byID(kind, id).body[key] = value
}

// Visit puts the server of somebody else on a network, and points an address of
// theirs at it where a router leads out.
func (c *Cloud) Visit(network string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := c.byID("networks", network)
	o := c.add("servers", n.region, "theirs", M{"status": "ACTIVE", "metadata": M{}, "flavorRef": "s-1"})
	o.standing = true
	p := c.port(n, c.subnetsOf(n.id)[0], o.id, "compute:"+Zone)
	if r := c.wayOut(p, c.generic.Outsides[0].ID); r != nil {
		c.add("floatingips", n.region, "", M{"port_id": p.id, "router_id": r.id, "floating_ip_address": "203.0.113.200", "floating_network_id": c.generic.Outsides[0].ID}).standing = true
	}
	return o.id
}
