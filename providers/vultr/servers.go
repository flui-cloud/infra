package vultr

import (
	"context"
	"encoding/base64"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/vultr/govultr/v3"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

const (
	maxScript = 32000
	// openHost turns off the firewall Vultr's Ubuntu starts with. It only lets
	// SSH in, and it stays on when there is none at Vultr to stand in front.
	openHost = "if command -v ufw >/dev/null 2>&1; then ufw --force disable || true; fi"
)

type serverState struct {
	Image  int      `json:"image,omitempty"`
	Keys   []string `json:"keys,omitempty"`
	Kind   string   `json:"kind,omitempty"`
	Volume int      `json:"volume,omitempty"`
}

type creation = steps.Op[contract.CreateServerParams, serverState]

var createServer = flow("prepare", map[string]action[contract.CreateServerParams, serverState]{
	"prepare":       prepare,
	"key":           keysForServer,
	"server":        makeServer,
	"running":       waitRunning,
	"volumes":       makeVolume,
	"volume-ready":  waitVolume,
	"volume-attach": attachVolume,
	"result":        result,
})

// accepted refuses what Vultr cannot do before anything is made.
func accepted(p *contract.CreateServerParams) error {
	switch {
	case p.Name == "":
		return protocol.Invalid("name", "The server needs a name.")
	case len(p.Networks) > 1:
		return protocol.Invalid("networks", "Flui puts a server at Vultr in one network.")
	case len(p.Firewalls) > 1:
		return protocol.Invalid("firewalls", "Vultr gives a server one firewall at a time.")
	case p.PublicAddress != "":
		return protocol.Invalid("publicAddress", "A server at Vultr has the public address it is born with, which stays for as long as the server does.")
	}
	if len(p.Networks) == 1 && p.Networks[0].Address != nil {
		return protocol.Invalid("networks", "Vultr chooses the address of a server in its network.")
	}
	for _, v := range p.Volumes {
		if v.SizeGb < 10 {
			return protocol.Invalid("volumes", "A volume at Vultr has at least 10 GB.")
		}
	}
	_, err := userData(p)
	return err
}

func prepare(ctx context.Context, a account, op *creation) (steps.Next, error) {
	p, st := &op.Params, &op.State
	if err := accepted(p); err != nil {
		return steps.Next{}, err
	}
	if err := a.offered(ctx, p); err != nil {
		return steps.Next{}, err
	}
	var err error
	if st.Image, err = a.image(ctx, p.Image); err != nil {
		return steps.Next{}, err
	}
	if err := a.surroundings(ctx, p); err != nil {
		return steps.Next{}, err
	}
	if len(p.Volumes) > 0 {
		if st.Kind, err = a.volumeKind(ctx, p.Location); err != nil {
			return steps.Next{}, err
		}
	}
	return steps.Go("key"), a.namesFree(ctx, op)
}

// surroundings are the network and the firewall the server is born in.
func (a account) surroundings(ctx context.Context, p *contract.CreateServerParams) error {
	if len(p.Networks) == 1 {
		_, id := module.Split(p.Networks[0].Ref)
		v, err := a.vpc(ctx, id)
		if err != nil {
			return err
		}
		if v.Region != p.Location {
			return protocol.Invalid("networks", "The network is in %s and the server in %s. They have to be in the same region.", v.Region, p.Location)
		}
	}
	if len(p.Firewalls) == 1 {
		_, id := module.Split(p.Firewalls[0])
		have, err := a.groupRules(ctx, id)
		if err != nil {
			return err
		}
		if len(have) == 0 {
			return protocol.Invalid("firewalls", "This firewall has no rules, and Vultr would let everything in. Set its rules first.")
		}
	}
	return nil
}

func (a account) offered(ctx context.Context, p *contract.CreateServerParams) error {
	plans, _, err := a.plans(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(plans, func(o govultr.Plan) bool { return o.ID == p.Machine })
	switch {
	case i < 0:
		return protocol.Invalid("machine", "%s is not a machine Flui can use at Vultr.", p.Machine)
	case !slices.Contains(plans[i].Locations, p.Location):
		return protocol.Invalid("machine", "%s is not offered in %s.", p.Machine, p.Location)
	case p.DiskGb > plans[i].Disk:
		return protocol.Invalid("diskGb", "%s comes with a disk of %d GB, which cannot be made larger.", p.Machine, plans[i].Disk)
	}
	return nil
}

// image finds a system by the start of its name, "Ubuntu 24.04 LTS x64".
func (a account) image(ctx context.Context, want contract.Image) (int, error) {
	all, err := every(ctx, a.OS.List)
	if err != nil {
		return 0, err
	}
	for _, o := range all {
		if want.OS == "ubuntu" && want.Version != "" && o.Family == want.OS && o.Arch == "x64" && strings.HasPrefix(o.Name, "Ubuntu "+want.Version+" ") {
			return o.ID, nil
		}
	}
	return 0, protocol.Invalid("image", "%s %s is not offered at Vultr by this module.", want.OS, want.Version)
}

// namesFree looks before anything is made, so that a taken name leaves
// nothing to clean up.
func (a account) namesFree(ctx context.Context, op *creation) error {
	if _, err := mine(ctx, a, op, serverKind, mainRole, op.Params.Name); err != nil {
		return err
	}
	for _, v := range op.Params.Volumes {
		if _, err := text(v.Name, op.Labels(v.Role, v.Labels)); err != nil {
			return err
		}
		if _, err := mine(ctx, a, op, volumeKind, v.Role, v.Name); err != nil {
			return err
		}
	}
	return nil
}

var forShell = regexp.MustCompile(`^#!.*\b(ba|da)?sh\b`)

// userData is Flui's script, with openHost as its first line when the server
// is born behind a firewall.
func userData(p *contract.CreateServerParams) (string, error) {
	if p.Bootstrap == nil || p.Bootstrap.Script == "" {
		return "", nil
	}
	first, rest, _ := strings.Cut(p.Bootstrap.Script, "\n")
	if !forShell.MatchString(first) {
		return "", protocol.Invalid("bootstrap", "The first script has to be one for the shell and start with #!.")
	}
	if over := len(p.Bootstrap.Script) - maxScript; over > 0 {
		return "", protocol.Invalid("bootstrap", "The first script is too long for Vultr by %d bytes.", over)
	}
	if len(p.Firewalls) == 0 {
		return p.Bootstrap.Script, nil
	}
	return first + "\n" + openHost + "\n" + rest, nil
}

func keysForServer(ctx context.Context, a account, op *creation) (steps.Next, error) {
	op.State.Keys = nil
	for _, k := range op.Params.SSHKeys {
		there, err := a.ensure(ctx, k.Name, k.PublicKey)
		if err != nil {
			return steps.Next{}, err
		}
		op.State.Keys = append(op.State.Keys, there.Key.ID)
	}
	return steps.Go("server"), nil
}

// order is what Vultr is asked for. Backups cost a fifth more and are only
// made when asked for.
func order(op *creation) (*govultr.InstanceCreateReq, error) {
	p := &op.Params
	script, err := userData(p)
	if err != nil {
		return nil, err
	}
	out := &govultr.InstanceCreateReq{Region: p.Location, Plan: p.Machine, Label: p.Name, Hostname: p.Name, OSID: op.State.Image,
		Tags: tags(op.Labels(mainRole, p.Labels)), SSHKeys: op.State.Keys, Backups: "disabled", ActivationEmail: new(false), EnableIPv6: new(false)}
	if script != "" {
		out.UserData = base64.StdEncoding.EncodeToString([]byte(script))
	}
	for _, n := range p.Networks {
		_, id := module.Split(n.Ref)
		out.AttachVPC = append(out.AttachVPC, id)
	}
	for _, f := range p.Firewalls {
		_, out.FirewallGroupID = module.Split(f)
	}
	return out, nil
}

func makeServer(ctx context.Context, a account, op *creation) (steps.Next, error) {
	_, wait, err := makeOnce(ctx, a, op, serverKind, mainRole, op.Params.Name, func(ctx context.Context) (string, string, error) {
		p, err := order(op)
		if err != nil {
			return "", "", err
		}
		i, err := asked(ctx, func(ctx context.Context) (*govultr.Instance, *http.Response, error) { return a.Instance.Create(ctx, p) })
		if err != nil {
			return "", "", err
		}
		return i.ID, p.Region, nil
	})
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	return steps.Go("running"), nil
}

func theServer(op *creation) *contract.Resource { return op.Resource(contract.TypeServer, mainRole) }

func waitRunning(ctx context.Context, a account, op *creation) (steps.Next, error) {
	i, err := a.instance(ctx, theServer(op).ID)
	if err != nil {
		return early(op, steps.Next{}, err, theServer(op))
	}
	placed := known4(i.MainIP) != "" && (len(op.Params.Networks) == 0 || i.InternalIP != "")
	if status(i) == contract.ServerRunning && placed {
		return steps.Go("volumes"), nil
	}
	return waiting("Waiting for the server to start", "The server did not start in time."), nil
}

func makeVolume(ctx context.Context, a account, op *creation) (steps.Next, error) {
	if op.State.Volume >= len(op.Params.Volumes) {
		return steps.Go("result"), nil
	}
	v := op.Params.Volumes[op.State.Volume]
	label, err := text(v.Name, op.Labels(v.Role, v.Labels))
	if err != nil {
		return steps.Next{}, err
	}
	_, wait, err := makeOnce(ctx, a, op, volumeKind, v.Role, v.Name, func(ctx context.Context) (string, string, error) {
		b, err := asked(ctx, func(ctx context.Context) (*govultr.BlockStorage, *http.Response, error) {
			return a.BlockStorage.Create(ctx, &govultr.BlockStorageCreate{Region: op.Params.Location, SizeGB: v.SizeGb, Label: label, BlockType: op.State.Kind})
		})
		if err != nil {
			return "", "", err
		}
		return b.ID, op.Params.Location, nil
	})
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	return steps.Go("volume-ready"), nil
}

func theVolume(op *creation) *contract.Resource {
	return op.Resource(contract.TypeVolume, op.Params.Volumes[op.State.Volume].Role)
}

func waitVolume(ctx context.Context, a account, op *creation) (steps.Next, error) {
	b, err := a.block(ctx, theVolume(op).ID)
	if err != nil {
		return early(op, steps.Next{}, err, theVolume(op))
	}
	if b.Status != "active" {
		return waiting("Waiting for the volume", "The volume was not ready in time."), nil
	}
	return steps.Go("volume-attach"), nil
}

func attachVolume(ctx context.Context, a account, op *creation) (steps.Next, error) {
	const progress = "Connecting the volume"
	b, err := a.block(ctx, theVolume(op).ID)
	if err != nil {
		return early(op, steps.Next{}, err, theVolume(op))
	}
	if b.AttachedToInstance == theServer(op).ID && b.MountID != "" {
		op.State.Volume++
		return steps.Go("volumes"), nil
	}
	if b.AttachedToInstance == "" {
		err = a.attach(ctx, b.ID, theServer(op).ID)
		if next, stuck := stubborn(err, progress); stuck {
			return next, nil
		}
	}
	return waiting(progress, "The volume was not connected in time."), err
}

func result(ctx context.Context, a account, op *creation) (steps.Next, error) {
	i, err := a.instance(ctx, theServer(op).ID)
	if err != nil {
		return early(op, steps.Next{}, err, theServer(op))
	}
	blocks, err := a.blocks(ctx)
	if err != nil {
		return steps.Next{}, err
	}
	out := toServer(i, blocks)
	if len(out.Volumes) < len(op.Params.Volumes) {
		return waiting("Waiting for the volumes", "The volumes were not connected in time."), nil
	}
	return steps.Finish(out), nil
}
