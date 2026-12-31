package azure

import (
	"context"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v9"

	"github.com/flui-cloud/infra/protocol"
)

// everyKind is how Azure calls the processors of all kinds together.
const everyKind = "cores"

// allowance is how many processors a subscription may have, and has.
type allowance struct{ used, most int64 }

// allowed is the allowance of each kind of processor in a region. A new
// subscription has none of the kinds Azure is short of. A region closed to
// most does not say, and is as good as one without limits.
func (a account) allowed(ctx context.Context, region string) (map[string]allowance, error) {
	all, err := listed(ctx, a.usage.NewListPager(region, nil), func(p armcompute.UsageClientListResponse) []*armcompute.Usage { return p.Value })
	if protocol.Is(err, protocol.InvalidRequest) {
		err = nil
	}
	out := map[string]allowance{}
	for _, u := range all {
		out[strings.ToLower(value(orNew(u.Name).Value))] = allowance{int64(value(u.CurrentValue)), value(u.Limit)}
	}
	return out, err
}

// never says why a machine is out of reach however empty the region is.
func (s size) never(may map[string]allowance) string {
	for _, kind := range []string{s.family, everyKind} {
		if one, known := may[kind]; known && one.most < int64(s.vcpu) {
			return "This subscription may not have as many processors of this kind here. Ask Azure for more under Quotas."
		}
	}
	return ""
}

// roomFor refuses a server before anything is made for it: Azure holds on to
// the volumes of one it refused, and they cannot be deleted for minutes.
func (a account) roomFor(ctx context.Context, region string, s size) error {
	may, err := a.allowed(ctx, region)
	if err != nil {
		return err
	}
	for _, kind := range []string{s.family, everyKind} {
		if one, known := may[kind]; known && one.used+int64(s.vcpu) > one.most {
			what := "of the kind of " + s.name
			if kind == everyKind {
				what = "of every kind together"
			}
			return protocol.Errorf(protocol.Quota, "This subscription of Azure may have %d processors %s in %s, and has %d. This server needs %d more. Ask Azure for more at https://portal.azure.com/#view/Microsoft_Azure_Capacity/QuotaMenuBlade/~/myQuotas, or choose another size.", one.most, what, region, one.used, s.vcpu)
		}
	}
	return nil
}
