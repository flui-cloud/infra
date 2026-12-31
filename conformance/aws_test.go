package conformance

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/internal/fakeaws"
	"github.com/flui-cloud/infra/protocol"
)

type awsWorld struct{ *fakeaws.Cloud }

func (w awsWorld) SetFaults(f Faults) {
	w.Cloud.SetFaults(fakeaws.Faults{HangAtWrite: f.HangAtWrite, FailAtWrite: f.FailAtWrite, Hidden: f.Hidden, Ready: 20 * time.Millisecond})
}

// hasty makes the module wait milliseconds where AWS needs seconds.
var hastyAWS = map[string]string{"paceText": "10ms", "settleText": "400ms", "trustText": "20ms"}

func awsAccount(t *testing.T) (*fakeaws.Cloud, *protocol.Connection) {
	c := fakeaws.New()
	server := httptest.NewServer(c)
	t.Cleanup(func() { server.CloseClientConnections(); server.Close() })
	return c, &protocol.Connection{ID: "c1", Secrets: map[string]string{"secretAccessKey": fakeaws.Secret},
		Settings: map[string]string{"accessKeyId": fakeaws.KeyID, "address": server.URL}}
}

var awsServer = contract.CreateServerParams{Name: "node-1", Machine: "t3.medium", Location: "eu-south-1", Zone: "eu-south-1a", Image: contract.Image{OS: "ubuntu", Version: "24.04"},
	Networks: []contract.ServerNetwork{{Ref: contract.Ref{ID: fakeaws.New().Default("eu-south-1"), Location: "eu-south-1"}}},
	SSHKeys:  []contract.ServerKey{{Name: "flui-abc", PublicKey: "ssh-ed25519 AAAAC3Nza flui"}}, PublicAddress: contract.FixedAddress,
	Bootstrap: &contract.Bootstrap{Script: "#!/bin/bash\necho hello\n"},
	Volumes:   []contract.VolumeToCreate{{Role: "shared", Name: "node-1-shared", SizeGb: 20}, {Role: "data", Name: "node-1-data", SizeGb: 10}}}

var awsNetwork = contract.CreateNetworkParams{Name: "net-1", Range: "10.0.0.0/16", Location: "eu-south-1",
	Subnets: []contract.SubnetParams{{Range: "10.0.1.0/24", Location: "eu-south-1a"}, {Range: "10.0.2.0/24", Location: "eu-south-1b"}}}

func TestAWS(t *testing.T) {
	t.Parallel()
	Run(t, Subject{
		Path: build(t, "flui-provider-aws", hastyAWS), Hidden: 150 * time.Millisecond, Secrets: []string{fakeaws.Secret},
		New: func(t *testing.T) (World, *protocol.Connection) {
			c, conn := awsAccount(t)
			return awsWorld{c}, conn
		},
		Creations: []Creation{
			{Method: "servers.create", Named: true, Things: 4, Params: awsServer},
			{Method: "networks.create", Named: true, Things: 4, Params: awsNetwork},
			{Method: "objectStorage.issueKey", Things: 1, Params: contract.IssueKeyParams{Bucket: "backups-1", Location: "eu-south-1", Name: "backups"},
				Usable: func(value json.RawMessage) bool {
					var k contract.IssuedKey
					return json.Unmarshal(value, &k) == nil && k.SecretKey == "storage-secret-"+k.AccessKey
				}},
		},
	})
}

type awsCase struct {
	Subject
	t     *testing.T
	cloud *fakeaws.Cloud
	p     *Process
	n     int
}

var quickAWS = fakeaws.Faults{Ready: 20 * time.Millisecond}

func (c *awsCase) run(method string, params, out any) *Outcome {
	c.t.Helper()
	c.n++
	o := c.finish(c.t, c.p, NewRecord(method, home, fmt.Sprintf("key-%d", c.n), params))
	if o.State == contract.Done && out != nil {
		if err := json.Unmarshal(o.Value, out); err != nil {
			c.t.Fatalf("%v: %s", err, o.Value)
		}
	}
	return o
}

func (c *awsCase) must(method string, params, out any) *Outcome {
	c.t.Helper()
	o := c.run(method, params, out)
	if o.State != contract.Done {
		c.t.Fatalf("%s: %v", method, o.Error)
	}
	return o
}

func (c *awsCase) refused(code protocol.Code, says, method string, params any) *Outcome {
	c.t.Helper()
	o := c.run(method, params, nil)
	if o.State != contract.Failed || o.Error == nil || o.Error.Code != code || !strings.Contains(o.Error.Message, says) {
		c.t.Fatalf("%s: %s %v", method, o.State, o.Error)
	}
	return o
}

func (c *awsCase) ask(method string, params, out any) error {
	raw, err := c.p.Call(method, c.connection, params, nil, 20*time.Second)
	if err == nil && out != nil {
		err = json.Unmarshal(raw, out)
	}
	return err
}

func (c *awsCase) told(method string, params, out any) {
	c.t.Helper()
	if err := c.ask(method, params, out); err != nil {
		c.t.Fatalf("%s: %v", method, err)
	}
}

// onAWS runs cases side by side, each on an account of its own.
func onAWS(t *testing.T) func(name string, f func(t *testing.T, c *awsCase)) {
	path := build(t, "flui-provider-aws", hastyAWS)
	return func(name string, f func(t *testing.T, c *awsCase)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cloud, conn := awsAccount(t)
			s := Subject{Path: path, connection: conn, world: awsWorld{cloud}}
			cloud.SetFaults(quickAWS)
			f(t, &awsCase{Subject: s, t: t, cloud: cloud, p: s.start(t)})
		})
	}
}

func network(c *awsCase) contract.Network {
	var n contract.Network
	c.must("networks.create", awsNetwork, &n)
	return n
}

// plain is a server with nothing beside it.
var plain = func() contract.CreateServerParams {
	p := awsServer
	p.Volumes, p.PublicAddress = nil, ""
	return p
}()

func within(n contract.Network) contract.CreateServerParams {
	p := plain
	p.Networks = []contract.ServerNetwork{{Ref: contract.Ref{ID: n.ID, Location: n.Location}}}
	return p
}

func TestAWSBehaviour(t *testing.T) {
	t.Parallel()
	try := onAWS(t)
	try("the permission that is missing is the one AWS names", func(t *testing.T, c *awsCase) {
		f := quickAWS
		f.Untagged = true
		c.cloud.SetFaults(f)
		c.refused(protocol.PermissionDenied, "ec2:CreateTags.", "networks.create", awsNetwork)
	})
	try("SSH keys", func(t *testing.T, c *awsCase) {
		k := contract.EnsureSSHKeyParams{Name: "k", PublicKey: "ssh-ed25519 AAAA one", Labels: contract.Labels{contract.LabelManagedBy: "flui-cloud"}}
		var r contract.EnsureSSHKeyResult
		c.told("sshKeys.ensure", k, &r)
		if !r.Created || c.cloud.Writes() != 1 {
			t.Fatalf("%+v %d", r, c.cloud.Writes())
		}
		k.PublicKey = "ssh-ed25519 AAAA another comment"
		if c.told("sshKeys.ensure", k, &r); r.Created {
			t.Fatalf("%+v", r)
		}
		k.PublicKey = "ssh-ed25519 BBBB"
		if err := c.ask("sshKeys.ensure", k, nil); !protocol.Is(err, protocol.Conflict) {
			t.Fatalf("%v", err)
		}
		var l contract.SSHKeysResult
		c.told("sshKeys.list", nil, &l)
		if len(l.Keys) != 1 || l.Keys[0].Labels[contract.LabelManagedBy] != "flui-cloud" {
			t.Fatalf("%+v", l)
		}
		p := plain
		p.SSHKeys = []contract.ServerKey{{Name: "k", PublicKey: "ssh-ed25519 AAAA one"}}
		c.must("servers.create", p, nil)
		c.cloud.AddKey("eu-south-1", "theirs")
		c.told("sshKeys.delete", contract.RefParams{Ref: contract.Ref{ID: "theirs"}}, nil)
		if c.cloud.Asked("DeleteKeyPair") != 0 {
			t.Fatal("it deleted the key of someone else")
		}
		c.told("sshKeys.delete", contract.RefParams{Ref: l.Keys[0].Ref}, nil)
		if c.cloud.Asked("DeleteKeyPair") != 2 {
			t.Fatal("a region kept the key")
		}
		c.told("sshKeys.list", nil, &l)
		if len(l.Keys) != 1 || l.Keys[0].Name != "theirs" {
			t.Fatalf("%+v", l)
		}
	})
	try("a storage key opens one bucket, and goes", func(t *testing.T, c *awsCase) {
		o := c.must("objectStorage.issueKey", contract.IssueKeyParams{Bucket: "backups-1", Name: "Backups"}, nil)
		if doc := c.cloud.Form("PutUserPolicy").Get("PolicyDocument"); strings.Count(doc, "arn:aws:s3:::") != 2 || !strings.Contains(doc, "arn:aws:s3:::backups-1/*") {
			t.Fatal(doc)
		}
		other := NewRecord("objectStorage.revokeKey", neighbor, "x", contract.RevokeKeyParams{Resources: o.Resources})
		if o := c.finish(t, c.p, other); o.State != contract.Failed {
			t.Fatal("another installation took the key away")
		}
		for range 2 {
			c.must("objectStorage.revokeKey", contract.RevokeKeyParams{Resources: o.Resources}, nil)
		}
		c.expect(t, 0)
		c.refused(protocol.InvalidRequest, "not the name of a bucket", "objectStorage.issueKey", contract.IssueKeyParams{Bucket: "a*"})
	})
	try("a storage key whose secret was lost does not stay", func(t *testing.T, c *awsCase) {
		f := quickAWS
		f.HangAtWrite = 3
		c.cloud.SetFaults(f)
		r := NewRecord("objectStorage.issueKey", home, "lost", contract.IssueKeyParams{Bucket: "backups-1", Name: "Backups"})
		c.until(t, c.p, r, 3)
		if last := c.cloud.Calls[len(c.cloud.Calls)-1]; last != "CreateAccessKey" || c.cloud.AccessKeys() != 1 {
			t.Fatal(last)
		}
		c.p = c.start(t)
		if o := c.finish(t, c.p, r); o.State != contract.Done || c.cloud.AccessKeys() != 1 {
			t.Fatalf("%v, %d keys", o.Error, c.cloud.AccessKeys())
		}
	})
	try("machines", func(t *testing.T, c *awsCase) {
		var m contract.MachinesResult
		c.told("catalogue.machines", contract.MachinesParams{}, &m)
		if len(m.Machines) != 2 {
			t.Fatalf("%+v", m)
		}
		small, large := m.Machines[0], m.Machines[1]
		if small.ID != "t3.medium" || small.MemoryGb != 4 || small.CPU != "shared" || len(small.Offers) != 2 || small.Offers[0].Hourly.Net != "0.0456" || !small.Offers[0].Orderable ||
			len(small.Offers[0].Zones) != 3 || small.Offers[0].Available != nil {
			t.Fatalf("%+v", small)
		}
		if large.Offers[0].Hourly.Net != "0.1176" || large.Offers[0].Orderable || large.Offers[0].Reason == "" {
			t.Fatalf("%+v", large)
		}
		c.told("catalogue.machines", contract.MachinesParams{Location: "eu-south-1a"}, &m)
		if len(m.Machines) != 1 || len(m.Machines[0].Offers) != 1 {
			t.Fatalf("%+v", m)
		}
		var p contract.PricesResult
		if c.told("catalogue.prices", contract.PricesParams{Location: "eu-south-1"}, &p); p.VolumePerGbMonth.Net != "0.0924" || p.AddressPerHour.Net != "0.005" {
			t.Fatalf("%+v", p)
		}
	})
	try("a key that may do less", func(t *testing.T, c *awsCase) {
		f := quickAWS
		f.Denied = []string{"GetProducts", "GetAccountPlanState", "DescribeAvailabilityZones@us-east-1", "ListUsers", "CreateVpc"}
		c.cloud.SetFaults(f)
		var r contract.ConnectionReport
		c.told("connection.check", nil, &r)
		if len(r.Locations) != 1 || r.Locations[0].Name != "Milan" || r.Account.Kind != contract.AccountUnknown || len(r.Warnings) != 1 || r.Warnings[0].Code != "no_prices" {
			t.Fatalf("%+v", r)
		}
		var m contract.MachinesResult
		c.told("catalogue.machines", contract.MachinesParams{}, &m)
		if len(m.Machines) != 2 || m.Machines[0].Offers[0].Hourly != nil || !m.Machines[0].Offers[0].Orderable {
			t.Fatalf("%+v", m)
		}
		c.find(t, c.p, home, "")
		o := c.refused(protocol.PermissionDenied, "ec2:CreateVpc", "networks.create", awsNetwork)
		if strings.Contains(o.Error.Message, fakeaws.Account) {
			t.Fatal(o.Error.Message)
		}
	})
	try("a trial says when it ends", func(t *testing.T, c *awsCase) {
		var r contract.ConnectionReport
		c.told("connection.check", nil, &r)
		if r.Account.Kind != contract.AccountTrial || r.Account.EndsAt == nil || r.Account.CreditLeft.Net != "87.50" || r.Account.Fingerprint != "aws:"+fakeaws.Account || len(r.Locations) != 2 {
			t.Fatalf("%+v", r.Account)
		}
	})
	try("the console", func(t *testing.T, c *awsCase) {
		var s contract.Server
		c.must("servers.create", plain, &s)
		var out contract.ConsoleOutput
		if c.told("console.output", contract.ConsoleParams{Ref: s.Ref, Lines: 2}, &out); out.Text != "two\nthree" {
			t.Fatalf("%q", out.Text)
		}
	})
	try("a secret is not sent in the clear", func(t *testing.T, c *awsCase) {
		c.connection.Settings["address"] = "http://example.com"
		if err := c.ask("connection.check", nil, nil); !protocol.Is(err, protocol.InvalidRequest) {
			t.Fatalf("%v", err)
		}
	})
}

// noise cannot be compressed much.
func noise(n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte('!' + rand.IntN(90))
	}
	return string(b)
}

// TestAWSGoneMidway deletes a server that goes away after it was found and
// before the module reads whose it is.
func TestAWSGoneMidway(t *testing.T) {
	t.Parallel()
	cloud := fakeaws.New()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if q, _ := url.QueryUnescape(string(body)); strings.Contains(q, "Name=instance-id") && strings.Contains(q, "tag:"+contract.LabelInstallation) {
			cloud.Vanish("instance")
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		cloud.ServeHTTP(w, r)
	}))
	t.Cleanup(func() { server.CloseClientConnections(); server.Close() })
	cloud.SetFaults(quickAWS)
	s := Subject{Path: build(t, "flui-provider-aws", hastyAWS), world: awsWorld{cloud}, connection: &protocol.Connection{ID: "c",
		Secrets: map[string]string{"secretAccessKey": fakeaws.Secret}, Settings: map[string]string{"accessKeyId": fakeaws.KeyID, "address": server.URL}}}
	c := &awsCase{Subject: s, t: t, cloud: cloud, p: s.start(t)}
	made := c.must("servers.create", plain, nil)
	c.must("resources.delete", contract.DeleteResourcesParams{Resources: made.Resources}, nil)
}
