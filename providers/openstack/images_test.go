package openstack

import (
	"testing"
	"time"

	cloud "github.com/flui-cloud/infra/openstack"
)

func image(name string, day int, properties map[string]any) cloud.Image {
	return cloud.Image{ID: name, Name: name, CreatedAt: time.Date(2026, 1, day, 0, 0, 0, 0, time.UTC), Properties: properties}
}

func TestChooseAPlainUbuntu(t *testing.T) {
	ours := map[string]any{"os_distro": "ubuntu", "os_version": "24.04"}
	for name, one := range map[string]struct {
		all  []cloud.Image
		want string
	}{
		// The names a real cloud shows, none of them with a property.
		"only names": {[]cloud.Image{image("Ubuntu 26.04", 9, nil), image("Ubuntu 24.04", 1, map[string]any{"image_original_user": "ubuntu"}), image("Ubuntu 24.04 - UEFI", 9, nil),
			image("Ubuntu 24.04 - NVIDIA - v580", 9, nil), image("Baremetal - Ubuntu 24.04", 9, nil), image("Ubuntu 22.04", 9, nil)}, "Ubuntu 24.04"},
		"a file name":       {[]cloud.Image{image("noble-server-cloudimg-amd64", 1, nil)}, "noble-server-cloudimg-amd64"},
		"a dated name":      {[]cloud.Image{image("ubuntu-24.04-x86_64-20260401", 1, nil)}, "ubuntu-24.04-x86_64-20260401"},
		"the newest":        {[]cloud.Image{image("Ubuntu 24.04", 1, ours), image("Ubuntu 24.04 LTS", 3, ours), image("Ubuntu 24.04 old", 9, ours)}, "Ubuntu 24.04 LTS"},
		"said by the cloud": {[]cloud.Image{image("golden-os", 1, ours)}, "golden-os"},
		"by its code name":  {[]cloud.Image{image("golden", 1, map[string]any{"os_distro": "ubuntu", "os_version": "noble"})}, "golden"},
		"another processor": {[]cloud.Image{image("Ubuntu 24.04", 1, map[string]any{"architecture": "aarch64"})}, ""},
		"another user":      {[]cloud.Image{image("Ubuntu 24.04", 1, map[string]any{"os_admin_user": "cloud"})}, ""},
		"a copy of a disk":  {[]cloud.Image{image("Ubuntu 24.04", 1, map[string]any{"image_type": "snapshot"})}, ""},
		"another system":    {[]cloud.Image{image("Ubuntu 24.04", 1, map[string]any{"os_distro": "debian", "os_version": "12"})}, ""},
		"with more inside":  {[]cloud.Image{image("Ubuntu 24.04 Docker", 1, ours), image("Ubuntu 24.04 something", 1, nil), image("Ubuntu Kubernetes 24.04", 1, ours)}, ""},
		"none":              {nil, ""},
	} {
		got := ""
		if found := releases[0].choose(one.all); found != nil {
			got = found.ID
		}
		if got != one.want {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestOfferedMachines(t *testing.T) {
	flavor := func(name string, specs map[string]string) cloud.Flavor {
		return cloud.Flavor{Name: name, VCPUs: 2, RAM: 4096, Disk: 40, ExtraSpecs: specs}
	}
	for _, name := range []string{"b3-8", "d2-4", "m1.medium", "SCS-2V-4-20s", "darwin-2", "c4-highcpu", "a1-ram2-disk20-perf1", "r3-16", "4C-8GB"} {
		if !offered(flavor(name, nil)) {
			t.Errorf("%s is left out", name)
		}
	}
	for _, name := range []string{"win-b3-8", "g1.gpu.large", "a100-180", "h100-380", "l40s-90", "rtx5000-28", "bm-baremetal", "vgpu-4", "m1.arm64", "nvidia-t4", "b300-1920"} {
		if offered(flavor(name, nil)) {
			t.Errorf("%s is offered", name)
		}
	}
	for key, v := range map[string]string{"pci_passthrough:alias": "t4:1", "resources:VGPU": "1", "resources:CUSTOM_BAREMETAL": "1", "capabilities:cpu_arch": "aarch64", "trait:HW_CPU_AARCH64": "required"} {
		if offered(flavor("plain", map[string]string{key: v})) {
			t.Errorf("%s is offered", key)
		}
	}
	if !offered(flavor("plain", map[string]string{"capabilities:cpu_arch": "x86_64", "hw:cpu_policy": "shared"})) || offered(cloud.Flavor{Name: "none"}) {
		t.Error("plain machines")
	}
}

func TestSystemOnAVolume(t *testing.T) {
	for _, one := range []struct{ disk, asked, image, want int }{{40, 0, 8, 0}, {40, 40, 0, 0}, {40, 80, 0, 80}, {0, 0, 0, 40}, {0, 30, 0, 30}, {0, 10, 0, 20}, {10, 0, 0, 40}, {20, 0, 30, 40}, {0, 0, 50, 50}} {
		if got := onVolume(cloud.Flavor{Disk: one.disk}, one.asked, one.image); got != one.want {
			t.Errorf("%+v gives %d", one, got)
		}
	}
}
