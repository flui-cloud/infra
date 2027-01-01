package openstack

import (
	"testing"

	cloud "github.com/flui-cloud/infra/openstack"
)

func TestMemoryOfAMachine(t *testing.T) {
	for megabytes, want := range map[int]float64{512: 0.5, 2000: 2, 4000: 3.9, 4096: 4, 60000: 58.6} {
		if got := toMachine(cloud.Flavor{Name: "m", RAM: megabytes, Disk: 50}).MemoryGb; got != want {
			t.Errorf("%d MB are %v GB, not %v", megabytes, got, want)
		}
	}
}
