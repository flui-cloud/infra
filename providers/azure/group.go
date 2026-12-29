package azure

import (
	"context"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/resources/armresources/v3"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/protocol"
	"github.com/flui-cloud/infra/steps"
)

// services are what a new subscription has to turn on before it can make
// anything of theirs.
var services = []string{"Microsoft.Compute", "Microsoft.Network"}

// prepared makes sure there is a resource group to work in, and that the
// subscription may use what goes in it. The group costs nothing and is never
// deleted: somebody may have put something of their own in it.
func prepared[P any](then string, where func(op *steps.Op[P, state]) string) action[P] {
	return func(ctx context.Context, a account, op *steps.Op[P, state]) (steps.Next, error) {
		r, _, err := a.resolve(ctx, "location", where(op))
		if err != nil {
			return steps.Next{}, err
		}
		_, err = a.groups.Get(ctx, a.group, nil)
		if err = said(err); protocol.Is(err, protocol.NotFound) {
			_, err = a.groups.CreateOrUpdate(ctx, a.group, armresources.ResourceGroup{Location: &r.name, Tags: pointed(map[string]string{contract.LabelManagedBy: contract.ManagedByFlui})}, nil)
			err = said(err)
			if protocol.Is(err, protocol.PermissionDenied) {
				err = protocol.Errorf(protocol.PermissionDenied, "This application may not make the resource group %s. Make it in Azure and give the application the role Contributor in it, and Reader in the subscription.", a.group)
			}
		}
		if err != nil {
			return steps.Next{}, err
		}
		for _, name := range services {
			if err := a.turnOn(ctx, name); err != nil {
				return steps.Next{}, err
			}
		}
		return steps.Go(then), nil
	}
}

// turnOn asks for a service, which Azure gives in a minute or two.
func (a account) turnOn(ctx context.Context, name string) error {
	s, err := a.services.Get(ctx, name, nil)
	if err = said(err); err != nil || strings.HasPrefix(value(s.RegistrationState), "Regist") {
		return err
	}
	_, err = a.services.Register(ctx, name, nil)
	if err = said(err); protocol.Is(err, protocol.PermissionDenied) {
		return protocol.Errorf(protocol.PermissionDenied, "The service %s is off in this subscription of Azure, and this application may not turn it on. Turn it on in Azure, under Resource providers.", name)
	}
	return err
}
