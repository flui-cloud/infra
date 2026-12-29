package azure

import (
	"context"
	"maps"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v9"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/network/armnetwork/v13"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

// cardUnder is the network card an address is on, or nothing.
func cardUnder(p *armnetwork.PublicIPAddress) string {
	link := strings.ToLower(value(orNew(orNew(p.Properties).IPConfiguration).ID))
	_, after, _ := strings.Cut(link, "/networkinterfaces/")
	card, _, _ := strings.Cut(after, "/")
	return card
}

func toAddress(p *armnetwork.PublicIPAddress, cards []*armnetwork.Interface, servers []*armcompute.VirtualMachine) contract.FixedPublicAddress {
	t := ofAddress(p)
	out := contract.FixedPublicAddress{Ref: t.ref(), IP: value(orNew(p.Properties).IPAddress), Labels: t.labels}
	for _, c := range cards {
		if on := cardUnder(p); on != "" && leaf(c.Name) == on {
			out.Server = holderOf(c, servers)
		}
	}
	return out
}

// listAddresses leaves out the ordinary ones, which go with their server and
// stay there.
func listAddresses(ctx context.Context, c *protocol.Connection, p contract.ListParams) (contract.AddressesResult, error) {
	out := contract.AddressesResult{Addresses: []contract.FixedPublicAddress{}}
	a, err := open(c)
	if err != nil {
		return out, err
	}
	var all []*armnetwork.PublicIPAddress
	var cards []*armnetwork.Interface
	var servers []*armcompute.VirtualMachine
	err = module.Together(ctx, module.Into(&all, a.allAddresses), module.Into(&cards, a.allCards), module.Into(&servers, a.allServers))
	for _, one := range all {
		if t := ofAddress(one); err == nil && t.labels[contract.LabelRole] != addressRole && t.carries(p.Labels) {
			out.Addresses = append(out.Addresses, toAddress(one, cards, servers))
		}
	}
	return out, err
}

const moving = "Moving the address"

type relocation = steps.Op[contract.MoveAddressParams, state]

// moveAddress lets another server answer on an address the world already
// knows. The server that had it may be gone. When it is not, it gets an
// ordinary address, without which it could not reach the internet.
var moveAddress = creating("take", map[string]action[contract.MoveAddressParams]{
	"take": func(ctx context.Context, a account, op *relocation) (steps.Next, error) {
		at, to, card, err := a.route(ctx, op)
		if err != nil {
			return steps.Next{}, err
		}
		id := ofServer(to).id
		if !settled(card) || ofAddress(at).state != succeeded {
			return waiting(moving), nil
		}
		on, here := cardUnder(at), leaf(card.Name)
		switch {
		case ofAddress(at).server != id:
			return waiting(moving), a.owned(ctx, at, id)
		case on == "":
			facing(card).PublicIPAddress = &armnetwork.PublicIPAddress{ID: at.ID}
			return waiting(moving), a.write(ctx, card)
		case on != here:
			return waiting(moving), a.swapped(ctx, op, on)
		case undone(card):
			return waiting(moving), a.write(ctx, card)
		}
		return steps.Go("tidy"), nil
	},
	// The ordinary address the server had until now would cost for nothing.
	"tidy": func(ctx context.Context, a account, op *relocation) (steps.Next, error) {
		at, to, _, err := a.route(ctx, op)
		if err != nil {
			return steps.Next{}, err
		}
		var all []*armnetwork.PublicIPAddress
		var cards []*armnetwork.Interface
		var servers []*armcompute.VirtualMachine
		if err := module.Together(ctx, module.Into(&all, a.allAddresses), module.Into(&cards, a.allCards), module.Into(&servers, a.allServers)); err != nil {
			return steps.Next{}, err
		}
		for _, one := range all {
			if t := ofAddress(one); ownedBy(t, ofServer(to).id) && t.labels[contract.LabelRole] == addressRole && cardUnder(one) == "" {
				return waiting(moving), a.dropAddress(ctx, t)
			}
		}
		return steps.Finish(toAddress(at, cards, servers)), nil
	},
})

// swapped takes the address off the card it is on and puts an ordinary one
// there, in the same change: at no time is that server left without any.
func (a account) swapped(ctx context.Context, op *relocation, on string) error {
	had, err := a.card(ctx, on)
	if err != nil || !settled(had) {
		return err
	}
	spare, ready, err := a.spare(ctx, op, had)
	if err != nil || !ready {
		return err
	}
	facing(had).PublicIPAddress = spare
	return a.write(ctx, had)
}

// spare is the ordinary address for the server a card is in, made when it is
// not there yet. A card without a server needs none.
func (a account) spare(ctx context.Context, op *relocation, had *armnetwork.Interface) (*armnetwork.PublicIPAddress, bool, error) {
	link := orNew(orNew(had.Properties).VirtualMachine).ID
	if value(link) == "" {
		return nil, true, nil
	}
	v, err := a.vm(ctx, leaf(link))
	if protocol.Is(err, protocol.NotFound) || err == nil && ofServer(v).state == deleting {
		return nil, true, nil
	}
	if err != nil {
		return nil, false, err
	}
	t := ofServer(v)
	m := a.anAddress(partName(t.name, addressRole, t.labels), t.title, t.region)
	m.server = t.id
	made, err := m.get(ctx)
	switch {
	case protocol.Is(err, protocol.NotFound):
		// It is a part of that server, as if made with it.
		labels := maps.Clone(t.labels)
		labels[contract.LabelRole] = addressRole
		tags, err := m.tags(labels, op.State.Mark)
		if err != nil {
			return nil, false, err
		}
		return nil, false, said(m.ask(ctx, tags))
	case err != nil:
		return nil, false, err
	case made.server != t.id:
		return nil, false, protocol.Errorf(protocol.Conflict, "Something named %q is already there in Azure.", m.name)
	}
	return &armnetwork.PublicIPAddress{ID: a.link(linkAddress, m.name)}, made.state == succeeded, nil
}

// route reads the address and where it goes.
func (a account) route(ctx context.Context, op *relocation) (*armnetwork.PublicIPAddress, *armcompute.VirtualMachine, *armnetwork.Interface, error) {
	at, err := byRef(ctx, op.Params.Ref, "fixed address", a.address, ofAddress)
	if err != nil {
		return nil, nil, nil, err
	}
	t := ofAddress(at)
	if t.labels[contract.LabelInstallation] != op.Installation {
		return nil, nil, nil, foreign(t.id)
	}
	if t.labels[contract.LabelRole] == addressRole {
		return nil, nil, nil, protocol.Invalid("ref", "%s is an ordinary address, which stays with its server.", value(orNew(at.Properties).IPAddress))
	}
	to, err := byRef(ctx, op.Params.Server, "server", a.vm, ofServer)
	if err != nil {
		return nil, nil, nil, err
	}
	if in := ofServer(to).region; in != t.region {
		return nil, nil, nil, protocol.Invalid("server", "The address is in %s and the server in %s. An address stays in its region.", t.region, in)
	}
	card, err := a.cardOf(ctx, to)
	return at, to, card, err
}

// owned writes on an address whose it is.
func (a account) owned(ctx context.Context, at *armnetwork.PublicIPAddress, server string) error {
	tags := maps.Clone(at.Tags)
	if tags == nil {
		tags = map[string]*string{}
	}
	tags[serverTag] = &server
	_, err := a.addresses.UpdateTags(ctx, a.group, value(at.Name), armnetwork.TagsObject{Tags: tags}, nil)
	return said(err)
}
