package openstack

import (
	"testing"

	"github.com/flui-cloud/infra/protocol"
)

func TestUnusableRegions(t *testing.T) {
	at := func(region, why string) outlook {
		o := outlook{site: site{region: region}}
		if why != "" {
			o.no = protocol.Errorf(protocol.NotSupported, "%s", why)
		}
		return o
	}
	got := unusable([]outlook{at("A", "Two networks."), at("B", ""), at("C", "Two networks."), at("D", "No network.")})
	want := []string{"Not usable now: A, C. Two networks.", "Not usable now: D. No network."}
	if len(got) != len(want) {
		t.Fatalf("%+v", got)
	}
	for i, w := range want {
		if got[i].Message != w {
			t.Errorf("%q is not %q", got[i].Message, w)
		}
	}
}
