package ovh

import (
	"context"
	_ "embed"
	"regexp"
	"slices"
	"strings"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/openstack"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

const (
	publicNetwork = "Ext-Net"
	mainRole      = "main"
	// maxUserData is what the compute service takes: 65535 bytes once encoded.
	maxUserData = 65535 / 4 * 3
)

// privateNIC runs before Flui's own first script. A private interface joined
// after the start is in no network configuration of the system, so it would
// stay down for good.
//
//go:embed private-nic.sh
var privateNIC string

var (
	// started are signs in the console that the system is running. The quotes
	// keep the first from matching the much earlier 'init-local'.
	started = []*regexp.Regexp{regexp.MustCompile(`running 'init'`), regexp.MustCompile(`ci-info:.*Net device info`)}
	// lostNIC is the system failing because the interface was not there yet.
	lostNIC = regexp.MustCompile(`Unable to find a system nic`)
	calmNIC = regexp.MustCompile(`finished at .+Datasource DataSourceOpenStackLocal`)
	noRoom  = regexp.MustCompile(`(?i)no valid host`)
)

type serverState struct {
	Region string `json:"region"`
	Zone   string `json:"zone,omitempty"`
	Flavor string `json:"flavor,omitempty"`
	Image  string `json:"image,omitempty"`
	Public string `json:"public,omitempty"`
	Net    int    `json:"net,omitempty"`
	Volume int    `json:"volume,omitempty"`
	// Seen is when the server had last changed before it was restarted.
	Seen string `json:"seen,omitempty"`
	// Until and After are moments, in milliseconds.
	Until int64 `json:"until,omitempty"`
	After int64 `json:"after,omitempty"`
}

type creation = steps.Op[contract.CreateServerParams, serverState]

var createServer = flow("prepare", map[string]action[contract.CreateServerParams, serverState]{
	"prepare":       prepare,
	"key":           keyForServer,
	"server":        makeServer,
	"active":        waitActive,
	"boot":          waitBoot,
	"attach":        attachNetworks,
	"crash":         watchForCrash,
	"reboot":        noteRestart,
	"restart":       restart,
	"back":          waitBack,
	"volumes":       makeVolume,
	volumeReady:     waitVolume,
	"volume-attach": attachVolume,
	"result":        result,
})

func prepare(ctx context.Context, s *openstack.Session, op *creation) (steps.Next, error) {
	p := &op.Params
	switch {
	case p.Name == "":
		return steps.Next{}, protocol.Invalid("name", "The server needs a name.")
	case len(p.Firewalls) > 0:
		return steps.Next{}, protocol.Invalid("firewalls", "OVHcloud has no firewall Flui can use. The one on the server is used instead.")
	case len(p.SSHKeys) > 1:
		return steps.Next{}, protocol.Invalid("sshKeys", "OVHcloud gives a new server one SSH key.")
	}
	if _, err := userData(p); err != nil {
		return steps.Next{}, err
	}
	for _, choose := range []func(context.Context, *openstack.Session, *creation) error{chooseRegion, chooseMachine, chooseImage, choosePublic} {
		if err := choose(ctx, s, op); err != nil {
			return steps.Next{}, err
		}
	}
	return steps.Go("key"), nil
}

func chooseRegion(_ context.Context, s *openstack.Session, op *creation) error {
	p, st := &op.Params, &op.State
	where := p.Location
	if p.Zone != "" {
		where = p.Zone
	}
	var err error
	if st.Region, err = resolve(s, where); err != nil {
		return err
	}
	st.Zone = zoneOf(where)
	// The network was made in one region and the server has to be in the same,
	// even when the location covers more than one.
	for _, n := range p.Networks {
		region, _ := module.Split(n.Ref)
		if region == "" {
			continue
		}
		if code(region) != code(st.Region) {
			return protocol.Invalid("networks", "The network is in %s and the server in %s. They have to be in the same location.", region, st.Region)
		}
		st.Region = region
	}
	return nil
}

func chooseMachine(ctx context.Context, s *openstack.Session, op *creation) error {
	p, st := &op.Params, &op.State
	flavors, err := s.Flavors(ctx, st.Region)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(flavors, func(f openstack.Flavor) bool { return f.Name == p.Machine })
	if i < 0 {
		return protocol.Invalid("machine", "%s is not offered in %s.", p.Machine, st.Region)
	}
	if p.DiskGb > flavors[i].DiskGb {
		return protocol.Invalid("diskGb", "%s has a disk of %d GB, which cannot grow.", p.Machine, flavors[i].DiskGb)
	}
	st.Flavor = flavors[i].ID
	return nil
}

func chooseImage(ctx context.Context, s *openstack.Session, op *creation) error {
	p, st := &op.Params, &op.State
	image, err := findImage(ctx, s, st.Region, regexp.MustCompile(`(?i)^`+regexp.QuoteMeta(p.Image.OS)+` `+regexp.QuoteMeta(p.Image.Version)+`$`))
	if err != nil {
		return err
	}
	if image == nil {
		return protocol.Invalid("image", "%s %s is not offered in %s.", p.Image.OS, p.Image.Version, st.Region)
	}
	st.Image = image.ID
	return nil
}

// choosePublic finds the network every server is reached through.
func choosePublic(ctx context.Context, s *openstack.Session, op *creation) error {
	st := &op.State
	networks, err := s.Networks(ctx, st.Region)
	if err != nil {
		return err
	}
	for _, n := range networks {
		if n.Name == publicNetwork {
			st.Public = n.ID
		}
	}
	if st.Public == "" {
		return protocol.Invalid("location", "%s has no public network for this account.", st.Region)
	}
	return nil
}

// findImage returns the newest image whose name matches, if there is one.
func findImage(ctx context.Context, s *openstack.Session, region string, name *regexp.Regexp) (*openstack.Image, error) {
	images, err := s.Images(ctx, region)
	if err != nil {
		return nil, err
	}
	var newest *openstack.Image
	for i := range images {
		if name.MatchString(images[i].Name) && (newest == nil || images[i].CreatedAt.After(newest.CreatedAt)) {
			newest = &images[i]
		}
	}
	return newest, nil
}

func userData(p *contract.CreateServerParams) (string, error) {
	script := ""
	if p.Bootstrap != nil {
		script = p.Bootstrap.Script
	}
	if script != "" && !strings.HasPrefix(script, "#!") {
		return "", protocol.Invalid("bootstrap", "The first script has to start with #!.")
	}
	if len(p.Networks) > 0 {
		first, rest, _ := strings.Cut(script, "\n")
		if first == "" {
			first = "#!/bin/bash"
		}
		script = first + privateNIC + rest
	}
	if len(script) > maxUserData {
		return "", protocol.Invalid("bootstrap", "The first script is too long for OVHcloud by %d bytes.", len(script)-maxUserData)
	}
	return script, nil
}

func keyForServer(ctx context.Context, s *openstack.Session, op *creation) (steps.Next, error) {
	for _, k := range op.Params.SSHKeys {
		if _, err := ensureIn(ctx, s, op.State.Region, k.Name, k.PublicKey); err != nil {
			return steps.Next{}, err
		}
	}
	return steps.Go("server"), nil
}

// makeServer starts the server on the public network alone. With a private one
// beside it from the start, OVHcloud leaves it without any address.
func makeServer(ctx context.Context, s *openstack.Session, op *creation) (steps.Next, error) {
	st := &op.State
	want := op.Labels(mainRole, op.Params.Labels)
	_, wait, err := op.Create(ctx, steps.Creation{
		Type: contract.TypeServer, Role: mainRole, Settle: settle,
		Find: func(ctx context.Context) (*contract.Resource, error) {
			all, err := s.Servers(ctx, st.Region)
			if err != nil {
				return nil, err
			}
			return pick(all, mine(op, mainRole), op.Params.Name, func(one openstack.Server) (contract.Labels, *contract.Resource) {
				return one.Metadata, serverResource(one, st.Region)
			})
		},
		Create: func(ctx context.Context) (*contract.Resource, error) {
			script, err := userData(&op.Params)
			if err != nil {
				return nil, err
			}
			n := openstack.NewServer{Name: op.Params.Name, Flavor: st.Flavor, Image: st.Image, Networks: []string{st.Public},
				UserData: script, Metadata: want, Zone: st.Zone}
			if len(op.Params.SSHKeys) > 0 {
				n.KeyName = op.Params.SSHKeys[0].Name
			}
			id, err := s.CreateServer(ctx, st.Region, n)
			if err != nil {
				return nil, err
			}
			return &contract.Resource{Ref: contract.Ref{ID: id, Location: st.Region}, Name: op.Params.Name}, nil
		},
	})
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	return steps.Go("active"), nil
}

// pick finds what an earlier attempt made. The name on something else means
// that it is taken.
func pick[T any](all []T, want contract.Labels, name string, read func(T) (contract.Labels, *contract.Resource)) (*contract.Resource, error) {
	busy := false
	for _, one := range all {
		has, r := read(one)
		if module.Has(has, want) {
			return r, nil
		}
		busy = busy || name != "" && r.Name == name
	}
	if busy {
		return nil, taken(name)
	}
	return nil, nil
}

func mine[P, S any](op *steps.Op[P, S], role string) contract.Labels {
	return contract.Labels{contract.LabelInstallation: op.Installation, contract.LabelKey: op.Key, contract.LabelRole: role}
}

func taken(name string) error {
	return protocol.Errorf(protocol.Conflict, "Something named %q already exists in this OVHcloud project.", name)
}

func serverResource(o openstack.Server, region string) *contract.Resource {
	r := &contract.Resource{Ref: contract.Ref{ID: o.ID, Location: region}, Type: contract.TypeServer, Name: o.Name,
		Role: o.Metadata[contract.LabelRole], Key: o.Metadata[contract.LabelKey]}
	if o.Created != nil {
		r.CreatedAt = *o.Created
	}
	return r
}

// current reads the server being made. Without one and without an error, the
// provider does not show it yet.
func current(ctx context.Context, s *openstack.Session, op *creation) (*openstack.Server, error) {
	r := op.Resource(contract.TypeServer, mainRole)
	o, err := s.Server(ctx, op.State.Region, r.ID)
	if protocol.Is(err, protocol.NotFound) && op.Young(r, settle) {
		return nil, nil
	}
	if protocol.Is(err, protocol.NotFound) {
		return nil, protocol.Errorf(protocol.NotFound, "The server was deleted while it was being made.")
	}
	if err != nil {
		return nil, err
	}
	if o.Status == "ERROR" {
		return nil, broken(o, op.State.Region)
	}
	return &o, nil
}

func broken(o openstack.Server, region string) error {
	if noRoom.MatchString(o.Fault.Message) {
		return protocol.Errorf(protocol.Capacity, "OVHcloud has no room for this machine in %s right now. Try another machine or another location.", region).
			From("fault", o.Fault.Message)
	}
	e := protocol.Errorf(protocol.InvalidRequest, "OVHcloud could not build the server.")
	if o.Fault.Message != "" {
		e.Message += " It said: " + o.Fault.Message
	}
	return e.From("fault", o.Fault.Message)
}

func tooSlow(what string) *protocol.Error { return protocol.Errorf(protocol.Unavailable, "%s", what) }

func waitActive(ctx context.Context, s *openstack.Session, op *creation) (steps.Next, error) {
	o, err := current(ctx, s, op)
	if err != nil {
		return steps.Next{}, err
	}
	if o == nil || o.Status != "ACTIVE" || public4(*o) == "" {
		return steps.Wait(pace, patient, "Waiting for the server to start", tooSlow("The server did not start in time.")), nil
	}
	// A volume has to be in the server's own zone, also when OVHcloud chose it.
	if zonesOf(op.State.Region) != nil {
		op.State.Zone = zoneOf(o.Zone)
	}
	if len(op.Params.Networks) == 0 {
		return steps.Go("volumes"), nil
	}
	return steps.Go("boot"), nil
}

func result(ctx context.Context, s *openstack.Session, op *creation) (steps.Next, error) {
	o, err := current(ctx, s, op)
	if err != nil {
		return steps.Next{}, err
	}
	if o == nil {
		return steps.Wait(pace, patient, "Waiting for the server", nil), nil
	}
	server, err := describe(ctx, s, op.State.Region, *o)
	if err != nil {
		return steps.Next{}, err
	}
	for i := range server.Volumes {
		for _, v := range op.Params.Volumes {
			if op.Resource(contract.TypeVolume, v.Role).ID == server.Volumes[i].ID {
				server.Volumes[i].Role, server.Volumes[i].SizeGb = v.Role, v.SizeGb
			}
		}
	}
	return steps.Finish(server), nil
}
