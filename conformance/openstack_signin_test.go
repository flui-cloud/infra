package conformance

import (
	"encoding/pem"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakeopenstack"
	"github.com/flui-cloud/infra/protocol"
)

func (c *openstackCase) check() contract.ConnectionReport {
	c.t.Helper()
	var out contract.ConnectionReport
	c.told("connection.check", struct{}{}, &out)
	return out
}

func (c *openstackCase) turned(code protocol.Code, says string) {
	c.t.Helper()
	// Each try is a sign-in of its own.
	if err := c.ask("connection.check", struct{}{}, nil); !protocol.Is(err, code) || !strings.Contains(err.Error(), says) {
		c.t.Errorf("%v", err)
	}
}

func warned(r contract.ConnectionReport, code string) *contract.Warning {
	if i := slices.IndexFunc(r.Warnings, func(w contract.Warning) bool { return w.Code == code }); i >= 0 {
		return &r.Warnings[i]
	}
	return nil
}

func without(r contract.ConnectionReport, method string) string {
	for _, m := range r.Unavailable {
		if m.Method == method {
			return m.Reason
		}
	}
	return ""
}

func TestOpenStackSignIn(t *testing.T) {
	plain := fakeopenstack.Options{}
	ends := time.Date(2027, 3, 4, 0, 0, 0, 0, time.UTC)
	tryAll(t, []scene{
		{"a credential that is no longer good", fakeopenstack.Options{Expired: true}, func(c *openstackCase) {
			c.turned(protocol.InvalidCredentials, "its last day may have passed")
		}},
		{"another secret", plain, func(c *openstackCase) {
			c.connection.Secrets["credentials"] = strings.ReplaceAll(c.connection.Secrets["credentials"], fakeopenstack.AppSecret, "something-else")
			c.turned(protocol.InvalidCredentials, "application credential was not accepted")
		}},
		{"a token that stops working", plain, func(c *openstackCase) {
			c.check()
			f := quick
			f.DropTokens = true
			c.cloud.SetFaults(f)
			c.answers(c.server(noDisks("node-1")))
		}},
		{"the last day", fakeopenstack.Options{Ends: &ends}, func(c *openstackCase) {
			if w := warned(c.check(), "credential_expires"); w == nil || w.At == nil || !w.At.Equal(ends) || !strings.Contains(w.Message, "4 March 2027") {
				c.t.Errorf("%+v", w)
			}
		}},
		{"only reading", fakeopenstack.Options{Roles: []string{"reader"}}, func(c *openstackCase) {
			r := c.check()
			if !strings.Contains(without(r, "servers.create"), "can only read") || without(r, "servers.list") != "" {
				c.t.Errorf("%+v", r.Unavailable)
			}
		}},
		{"roles with names of their own", fakeopenstack.Options{Roles: []string{"compute_operator", "reader", "network_operator"}}, func(c *openstackCase) {
			if r := c.check(); len(r.Unavailable)+len(r.Warnings) > 0 || r.Account.Fingerprint != "openstack:"+fakeopenstack.Project || r.Account.Label != "flui tests" {
				c.t.Errorf("%+v", r)
			}
		}},
		{"no volumes", fakeopenstack.Options{Storage: "none"}, func(c *openstackCase) {
			r := c.check()
			if warned(r, "no_block_storage") == nil || without(r, "volumes.list") == "" || without(r, "servers.create") != "" {
				c.t.Errorf("%+v", r)
			}
			if slices.Contains(c.machines(), "b.medium") {
				c.t.Error("a machine without a disk is offered")
			}
		}},
		{"machines", plain, func(c *openstackCase) {
			if got := strings.Join(c.machines(), " "); got != "m1.small b.medium m1.medium c.dedicated" {
				c.t.Error(got)
			}
		}},
		{"machines nobody says much about", fakeopenstack.Options{Old: true}, func(c *openstackCase) {
			if got := strings.Join(c.machines(), " "); got != "m1.small b.medium m1.medium c.dedicated compute-fast" {
				c.t.Error(got)
			}
		}},
		{"no Ubuntu", fakeopenstack.Options{Images: []fakeopenstack.M{{"id": "i", "name": "Ubuntu 24.04 - NVIDIA - v580", "status": "active"}}}, func(c *openstackCase) {
			r := c.check()
			if w := warned(r, "no_ubuntu_image"); len(r.Warnings) != 2 || w == nil || !strings.Contains(w.Message, "noble-server-cloudimg-amd64.img") {
				c.t.Errorf("%+v", r.Warnings)
			}
			c.refused(protocol.InvalidRequest, "no plain Ubuntu 24.04 image", "servers.create", noDisks("node-1"))
		}},
		{"more than one region", fakeopenstack.Options{Regions: []string{"West", "East"}}, func(c *openstackCase) {
			if r := c.check(); len(r.Locations) != 2 || r.Locations[0].ID != "East" || !r.Locations[1].Available {
				c.t.Errorf("%+v", r.Locations)
			}
			p := genericNetwork
			p.Location, p.Subnets = "east", nil
			var net contract.Network
			c.must("networks.create", p, &net)
			s := noDisks("node-1")
			s.Location, s.Networks = "East", []contract.ServerNetwork{{Ref: net.Ref}}
			o := c.server(s)
			c.answers(o)
			c.must("servers.delete", contract.RefParams{Ref: contract.Ref{ID: o.ID}}, nil)
			c.must("networks.delete", contract.RefParams{Ref: contract.Ref{ID: net.ID}}, nil)
			c.left(0)
		}},
		{"more than one public network", fakeopenstack.Options{Outsides: []fakeopenstack.Outside{{ID: fakeOuter, Name: "internet"}, {ID: "networks-office", Name: "office"}}}, func(c *openstackCase) {
			c.turned(protocol.InvalidRequest, "the one to use: internet, office.")
		}},
		{"nowhere to be reached", fakeopenstack.Options{Outsides: []fakeopenstack.Outside{}, Alone: true}, func(c *openstackCase) {
			r := c.check()
			if !strings.Contains(without(r, "servers.create"), "no public network") || r.Locations[0].Available {
				c.t.Errorf("%+v", r)
			}
		}},
		{"nobody is let in", fakeopenstack.Options{Quotas: map[string]int{"security_group": 0}}, func(c *openstackCase) {
			if r := c.check(); !strings.Contains(without(r, "networks.create"), "default security group") {
				c.t.Errorf("%+v", r)
			}
		}},
		{"limits nobody tells", fakeopenstack.Options{QuotaStatus: 403}, func(c *openstackCase) {
			for _, l := range c.check().Limits {
				if l.Name == "routers" || l.Max == 0 {
					c.t.Errorf("%+v", l)
				}
			}
		}},
		{"public addresses of a company", fakeopenstack.Options{Outsides: []fakeopenstack.Outside{{ID: fakeOuter, Name: "office", Shared: true, Range: "172.24.4.0/24"}}}, func(c *openstackCase) {
			if r := c.check(); warned(r, "address_not_public") == nil || len(r.Unavailable) > 0 {
				c.t.Errorf("%+v", r)
			}
		}},
		{"public addresses of a company, which are hidden", plain, func(c *openstackCase) {
			if r := c.check(); len(r.Warnings) > 0 {
				c.t.Errorf("%+v", r.Warnings)
			}
			c.cloud.Put("floatingips", "RegionOne", "", fakeopenstack.M{"port_id": nil, "floating_ip_address": "172.24.4.9", "floating_network_id": fakeOuter})
			if r := c.check(); warned(r, "address_not_public") == nil {
				c.t.Errorf("%+v", r.Warnings)
			}
		}},
		{"a catalogue in the clear", fakeopenstack.Options{Clear: true}, func(c *openstackCase) {
			c.turned(protocol.InvalidRequest, "answers without encryption")
		}},
		{"only from inside", fakeopenstack.Options{Internal: true}, func(c *openstackCase) {
			c.turned(protocol.PermissionDenied, "no region with both servers and networks")
			c.connection.Secrets["credentials"] = strings.ReplaceAll(c.connection.Secrets["credentials"], `"public"`, `"internal"`)
			c.check()
			c.answers(c.server(noDisks("node-1")))
		}},
	})
}

func (c *openstackCase) machines() []string {
	c.t.Helper()
	var out contract.MachinesResult
	c.told("catalogue.machines", struct{}{}, &out)
	names := []string{}
	for _, m := range out.Machines {
		names = append(names, m.ID)
	}
	return names
}

func TestOpenStackUsers(t *testing.T) {
	path := build(t, "flui-provider-openstack", swift)
	for name, one := range map[string]struct {
		file     string
		projects []string
		code     protocol.Code
		says     string
	}{
		"a project in the file":      {file: userFile, projects: []string{"another"}},
		"the only project":           {file: strings.NewReplacer("export OS_PROJECT_ID", "#", "export OS_PROJECT_NAME", "#").Replace(userFile)},
		"more than one project":      {strings.NewReplacer("export OS_PROJECT_ID", "#", "export OS_PROJECT_NAME", "#").Replace(userFile), []string{"another"}, protocol.InvalidRequest, "flui tests, another"},
		"a user that does not exist": {strings.ReplaceAll(userFile, "user-fake", "nobody"), nil, protocol.InvalidCredentials, "username or the password"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := &openstackCase{bench[*fakeopenstack.Cloud]{t: t}}
			c.Path = path
			c.cloud, c.connection = genericCloud(t, fakeopenstack.Options{Projects: one.projects}, one.file)
			c.connection.Secrets["password"] = fakeopenstack.Password
			c.p = c.start(t)
			if one.code != "" {
				c.turned(one.code, one.says)
				return
			}
			c.check()
		})
	}
}

// A cloud of a company signs its own certificate, and the module has to be told
// which authority that is.
func TestOpenStackCertificates(t *testing.T) {
	path := build(t, "flui-provider-openstack", swift)
	cloud := fakeopenstack.Generic(fakeopenstack.Options{})
	server := httptest.NewTLSServer(cloud)
	t.Cleanup(server.Close)
	authority := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
	c := &openstackCase{bench[*fakeopenstack.Cloud]{t: t, cloud: cloud}}
	c.Path, c.connection = path, &protocol.Connection{ID: "c1", Secrets: map[string]string{"credentials": fmt.Sprintf(appFile, server.URL)}, Settings: map[string]string{}}
	c.p = c.start(t)
	c.turned(protocol.InvalidRequest, "Paste the certificate of that authority")
	c.connection.Settings["certificate"] = "hello"
	c.turned(protocol.InvalidRequest, "This is not a certificate")
	c.connection.Settings["certificate"] = authority
	c.check()
	c.answers(c.server(noDisks("node-1")))
	c.connection.Secrets["credentials"] = strings.ReplaceAll(c.connection.Secrets["credentials"], "127.0.0.1", "localhost")
	c.turned(protocol.InvalidRequest, "is for another name")
}
