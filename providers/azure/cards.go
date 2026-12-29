package azure

import (
	"context"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v9"
	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/network/armnetwork/v13"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
)

// A server of Azure has no network and no address of its own: its network card
// has them, and the firewall too.

// facing is where a card has its addresses, or nothing.
func facing(c *armnetwork.Interface) *armnetwork.InterfaceIPConfigurationPropertiesFormat {
	all := orNew(c.Properties).IPConfigurations
	for _, one := range all {
		if p := orNew(one.Properties); value(p.Primary) || len(all) == 1 {
			return p
		}
	}
	return orNew[armnetwork.InterfaceIPConfigurationPropertiesFormat](nil)
}

// within is the network and the subnet of a card.
func within(c *armnetwork.Interface) (network, subnet string) {
	parts := strings.Split(strings.ToLower(value(orNew(facing(c).Subnet).ID)), "/")
	if len(parts) < 4 {
		return "", ""
	}
	return parts[len(parts)-3], parts[len(parts)-1]
}

// holderOf is the server a card is in.
func holderOf(c *armnetwork.Interface, servers []*armcompute.VirtualMachine) string {
	return idOf(orNew(orNew(c.Properties).VirtualMachine).ID, servers)
}

// idOf is the id of a server from the link other things know it by.
func idOf(link *string, servers []*armcompute.VirtualMachine) string {
	for _, v := range servers {
		if value(link) != "" && leaf(v.Name) == leaf(link) {
			return ofServer(v).id
		}
	}
	return ""
}

// cardOf is the network card of a server.
func (a account) cardOf(ctx context.Context, v *armcompute.VirtualMachine) (*armnetwork.Interface, error) {
	all := orNew(orNew(v.Properties).NetworkProfile).NetworkInterfaces
	for _, one := range all {
		if value(orNew(one.Properties).Primary) || len(all) == 1 {
			return a.card(ctx, leaf(one.ID))
		}
	}
	return nil, protocol.Errorf(protocol.InvalidRequest, "The server %s has no network card.", ofServer(v).title)
}

// settled says a card can be changed.
func settled(c *armnetwork.Interface) bool {
	s := ofCard(c).state
	return s == succeeded || s == failed
}

// undone says that Azure gave up on the last change to a card: it shows what was
// asked, not what is there, and wants to be asked again.
func undone(c *armnetwork.Interface) bool { return ofCard(c).state == failed }

// write puts a card back as it was read, with what was changed in it.
func (a account) write(ctx context.Context, c *armnetwork.Interface) error {
	_, err := a.cards.BeginCreateOrUpdate(ctx, a.group, value(c.Name), *c, nil)
	return said(err)
}

func (a account) dropCard(ctx context.Context, t thing) error {
	if t.state == deleting {
		return nil
	}
	_, err := a.cards.BeginDelete(ctx, a.group, t.name, nil)
	return going(err)
}

func (a account) dropAddress(ctx context.Context, t thing) error {
	if t.state == deleting {
		return nil
	}
	_, err := a.addresses.BeginDelete(ctx, a.group, t.name, nil)
	return going(err)
}

// ownedBy says a thing goes away with a server.
func ownedBy(t thing, server string) bool {
	return t.server == server && t.labels[contract.LabelManagedBy] == contract.ManagedByFlui
}
