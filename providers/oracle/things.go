package oracle

import (
	"time"

	"github.com/oracle/oci-go-sdk/v65/common"
	"github.com/oracle/oci-go-sdk/v65/core"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
)

const (
	// serverTag is, on a fixed address, the server it goes with.
	serverTag = "flui-server"
)

// thing is what everything at Oracle has in common.
type thing struct {
	kind             contract.ResourceType
	id, name, region string
	labels           contract.Labels
	made             time.Time
	// leaving is something on its way out.
	leaving bool
}

func thingOf(kind contract.ResourceType, r region, id, name *string, tags map[string]string, made *common.SDKTime, state string) thing {
	t := thing{kind: kind, id: value(id), name: value(name), region: r.name, labels: module.Untagged(tags, serverTag), leaving: state == "TERMINATING"}
	if made != nil {
		t.made = made.Time
	}
	return t
}

func (t thing) ref() contract.Ref { return contract.Ref{ID: t.id, Location: t.region} }

func (t thing) resource() *contract.Resource {
	return &contract.Resource{Ref: t.ref(), Type: t.kind, Name: t.name, Role: t.labels[contract.LabelRole], Key: t.labels[contract.LabelKey], CreatedAt: t.made}
}

func (t thing) carries(want contract.Labels) bool { return module.Has(t.labels, want) }

func (r region) ofServer(i core.Instance) thing {
	return thingOf(contract.TypeServer, r, i.Id, i.DisplayName, i.FreeformTags, i.TimeCreated, string(i.LifecycleState))
}

func (r region) ofVolume(v core.Volume) thing {
	return thingOf(contract.TypeVolume, r, v.Id, v.DisplayName, v.FreeformTags, v.TimeCreated, string(v.LifecycleState))
}

func (r region) ofAddress(p core.PublicIp) thing {
	return thingOf(contract.TypeAddress, r, p.Id, p.DisplayName, p.FreeformTags, p.TimeCreated, string(p.LifecycleState))
}

func (r region) ofWall(g core.NetworkSecurityGroup) thing {
	return thingOf(contract.TypeFirewall, r, g.Id, g.DisplayName, g.FreeformTags, g.TimeCreated, string(g.LifecycleState))
}

func (r region) ofSubnet(s core.Subnet) thing {
	return thingOf(contract.TypeSubnet, r, s.Id, s.DisplayName, s.FreeformTags, s.TimeCreated, string(s.LifecycleState))
}

func (r region) ofGateway(g core.InternetGateway) thing {
	return thingOf(contract.TypeGateway, r, g.Id, g.DisplayName, g.FreeformTags, g.TimeCreated, string(g.LifecycleState))
}

func (r region) ofNetwork(v core.Vcn) thing {
	return thingOf(contract.TypeNetwork, r, v.Id, v.DisplayName, v.FreeformTags, v.TimeCreated, string(v.LifecycleState))
}
