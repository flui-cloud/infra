package proxmox

import (
	"context"
	"maps"
	"net/http"
	"net/url"
	"strings"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

const (
	mainRole    = "main"
	initialUser = "ubuntu"
	maxVolumes  = 29
	inARow      = 5
	// highest is the largest number Proxmox gives a server.
	highest = 999999999
)

type making = steps.Op[contract.CreateServerParams, state]

// createServer first takes a number with nothing but the notes on it. From then
// on the server can be found again, whatever happens to the rest.
var createServer = flow("plan", map[string]action[contract.CreateServerParams]{
	"plan": plan, "image": getImage, "reserve": reserve, "disks": giveDisks, "grow": grow, "start": start,
})

func reserve(ctx context.Context, a account, op *making) (steps.Next, error) {
	made, wait, err := op.Create(ctx, steps.Creation{Type: contract.TypeServer, Role: mainRole, Settle: settle,
		Find: func(ctx context.Context) (*contract.Resource, error) {
			all, err := a.ours(ctx)
			for _, s := range all {
				if err == nil && s.carries(mine(op)) {
					return s.resource(), nil
				}
			}
			if err != nil || op.Attempt == 1 {
				return nil, err
			}
			return nil, a.unfinished(ctx, op.State.Node)
		},
		Create: func(ctx context.Context) (*contract.Resource, error) { return a.empty(ctx, op) }})
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	return steps.Go("disks"), a.renamed(op, made)
}

// unfinished waits for servers still being made, whose notes nobody can read
// yet: the last attempt can have asked for one of them.
func (a account) unfinished(ctx context.Context, node string) error {
	for range inARow {
		n, err := a.running(ctx, node, url.Values{"typefilter": {"qmcreate"}})
		if err != nil || n == 0 {
			return err
		}
		if err := pause(ctx); err != nil {
			return err
		}
	}
	return protocol.Errorf(protocol.Unavailable, "Proxmox is still making a server on %s.", node)
}

// renamed keeps the mark of a server an earlier try made.
func (a account) renamed(op *making, made *contract.Resource) error {
	_, id, err := numbered(made.ID, "server")
	op.State.Mark = id
	return err
}

// empty makes a server without disks. The number is only a proposal: another
// can take it first, and then nothing was made.
func (a account) empty(ctx context.Context, op *making) (*contract.Resource, error) {
	size, err := profileOf(op.Params.Machine)
	if err != nil {
		return nil, err
	}
	form := url.Values{}
	for k, v := range map[string]string{
		"name": hostname(op.Params.Name), "tags": tag,
		"cores": text(size.cpus), "memory": text(size.memory * 1024), "cpu": "x86-64-v2-AES", "ostype": "l26", "scsihw": "virtio-scsi-pci",
		// The images of Ubuntu write there while they start, and wait without it.
		"serial0": "socket", "onboot": "1", "net0": "virtio,bridge=" + op.State.Bridge,
		"ciuser": initialUser, "sshkeys": written(op.Params.SSHKeys), "ciupgrade": "0",
	} {
		form.Set(k, v)
	}
	for range inARow {
		lines, err := a.lines(ctx, op.Params)
		if err != nil {
			return nil, err
		}
		maps.Copy(form, lines)
		number, err := read[plain](ctx, a, "/cluster/nextid", nil)
		if err != nil {
			return nil, err
		}
		notes, err := notesFor(op, int(number.number()))
		if err != nil {
			return nil, err
		}
		form.Set("description", notes)
		form.Set("vmid", string(number))
		upid, err := a.change(ctx, http.MethodPost, onNode(op.State.Node)+"/qemu", form)
		if says(err, taken) {
			continue
		}
		if err != nil {
			return nil, err
		}
		op.State.Task = upid
		return &contract.Resource{Ref: contract.Ref{ID: string(number) + ":" + op.State.Mark, Location: op.State.Node}, Name: op.Params.Name}, nil
	}
	return nil, protocol.Errorf(protocol.Unavailable, "Others are making servers on this Proxmox right now.")
}

// begun is the server of this operation once nothing else is going on with it,
// or what to wait for.
func begun(ctx context.Context, a account, op *making, doing string) (server, *steps.Next, error) {
	r := op.Resource(contract.TypeServer, mainRole)
	if r == nil {
		return server{}, nil, protocol.Errorf(protocol.Internal, "The operation lost its server.")
	}
	s, err := a.server(ctx, r.Ref)
	if protocol.Is(err, protocol.NotFound) {
		if op.State.Task != "" {
			// It can say why there is no server, or still be making it.
			over, err := quiet(ctx, a, op, op.State.Node, url.Values{"vmid": {strings.Split(r.ID, ":")[0]}})
			if err != nil {
				return server{}, nil, err
			}
			if !over {
				return server{}, new(waiting(doing)), nil
			}
		}
		if op.Young(r, settle) {
			return server{}, new(waiting(doing)), nil
		}
		return server{}, nil, protocol.Errorf(protocol.Unavailable, "%s went away while it was being made.", op.Params.Name)
	}
	if err != nil {
		return server{}, nil, err
	}
	return still(ctx, a, op, s, doing)
}

// still is the server once nothing is going on with it. What was asked for may
// have ended after it was read, so then it is read again.
func still(ctx context.Context, a account, op *making, s server, doing string) (server, *steps.Next, error) {
	asked := op.State.Task != ""
	idle, err := calm(ctx, a, op, s)
	if err != nil {
		return server{}, nil, err
	}
	if !idle {
		return server{}, new(waiting(doing)), nil
	}
	if asked {
		s, err = a.server(ctx, op.Resource(contract.TypeServer, mainRole).Ref)
	}
	return s, nil, err
}

func giveDisks(ctx context.Context, a account, op *making) (steps.Next, error) {
	const doing = "Making the disks"
	s, wait, err := begun(ctx, a, op, doing)
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	form, err := disksFor(op, s.config["digest"])
	if err != nil {
		return steps.Next{}, err
	}
	// A task that stopped half-way leaves disks that are made and not yet on the
	// server. Asked for again, they would be made twice.
	there, err := read[config](ctx, a, s.path()+"/config", url.Values{"current": {"1"}})
	if err != nil {
		return steps.Next{}, moved(err)
	}
	done := true
	for name := range form {
		if name == "digest" || name == "boot" {
			continue
		}
		done = done && there[name] != ""
		if s.config[name] != "" {
			delete(form, name)
		}
	}
	if done {
		return steps.Go("grow"), nil
	}
	return asking(ctx, a, op, http.MethodPost, s.path()+"/config", form, doing)
}

func disksFor(op *making, digest plain) (url.Values, error) {
	file, _, err := imageFor(op.Params.Image)
	if err != nil {
		return nil, err
	}
	storage := op.State.Storage
	form := url.Values{
		"scsi0": {storage + ":0,import-from=" + op.State.Images + ":import/" + file + ",discard=on"},
		"ide2":  {storage + ":cloudinit"}, "boot": {"order=scsi0"},
		// Asked twice, the second one finds the server changed and does nothing.
		"digest": {string(digest)},
	}
	for i, v := range op.Params.Volumes {
		form.Set(slot(i), storage+":"+text(v.SizeGb)+",discard=on")
	}
	return form, nil
}

func grow(ctx context.Context, a account, op *making) (steps.Next, error) {
	const doing = "Enlarging the disk of the system"
	s, wait, err := begun(ctx, a, op, doing)
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	want := op.Params.DiskGb
	if want == 0 {
		want = usualDisk
	}
	if _, with := parts(s.config["scsi0"]); gigabytes(with["size"]) >= want {
		return steps.Go("start"), nil
	}
	return asking(ctx, a, op, http.MethodPut, s.path()+"/resize", url.Values{"disk": {"scsi0"}, "size": {text(want) + "G"}}, doing)
}

func start(ctx context.Context, a account, op *making) (steps.Next, error) {
	const doing = "Starting the server"
	s, wait, err := begun(ctx, a, op, doing)
	if wait != nil || err != nil {
		return steps.OrWait(wait), err
	}
	now, err := a.now(ctx, s)
	if err != nil {
		return steps.Next{}, err
	}
	if now.Status != "running" {
		// The address is read when the server starts for the first time.
		form, err := a.apart(ctx, op, s)
		if err != nil {
			return steps.Next{}, err
		}
		if form != nil {
			return asking(ctx, a, op, http.MethodPost, s.path()+"/config", form, "Choosing an address")
		}
		return asking(ctx, a, op, http.MethodPost, s.path()+"/status/start", url.Values{}, doing)
	}
	return steps.Finish(toServer(s, now)), nil
}
