package openstack

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/flui-cloud/infra/contract"
	cloud "github.com/flui-cloud/infra/openstack"
	"github.com/flui-cloud/infra/protocol"
)

const initialUser = "ubuntu"

// release is a version of Ubuntu and the name it is also known by.
type release struct{ version, code string }

var releases = []release{{"24.04", "noble"}, {"22.04", "jammy"}}

var (
	words = regexp.MustCompile(`[A-Za-z]+`)
	// harmless are the words of an image that is only Ubuntu.
	harmless = []string{"ubuntu", "lts", "noble", "numbat", "jammy", "jellyfish", "server", "cloud", "cloudimg", "cloudimage", "image", "img", "qcow", "raw",
		"amd", "x", "x86", "official", "canonical", "standard", "base", "latest", "current", "generic", "release", "v", "build", "t", "z", "daily"}
	// other are the ones of an image made for something else.
	other = []string{"gpu", "vgpu", "nvidia", "cuda", "kubernetes", "kube", "capi", "docker", "desktop", "minimal", "baremetal", "metal", "arm", "aarch", "ppc", "windows", "snapshot", "backup"}
)

// plainness is how sure it is that an image is only Ubuntu: zero is sure, one is
// probable and two is no.
func plainness(name string) int {
	out := 0
	for _, w := range words.FindAllString(strings.ToLower(name), -1) {
		if slices.Contains(other, w) {
			return 2
		}
		if !slices.Contains(harmless, w) {
			out = 1
		}
	}
	return out
}

func property(i cloud.Image, key string) string {
	v, there := i.Properties[key]
	if !there || v == nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(fmt.Sprint(v)))
}

// fits says how well an image is this release. What the cloud writes about it
// counts more than its name, which is all there is on some.
func (r release) fits(i cloud.Image) int {
	plain := plainness(i.Name)
	arch := property(i, "architecture") + property(i, "hw_architecture")
	user := property(i, "os_admin_user") + property(i, "image_original_user")
	switch {
	case plain == 2, property(i, "image_type") == "snapshot", arch != "" && !strings.Contains(arch, "x86_64") && !strings.Contains(arch, "amd64"),
		user != "" && user != initialUser && user != initialUser+initialUser:
		return 2
	}
	distro, version := property(i, "os_distro"), property(i, "os_version")
	if distro != "" && version != "" {
		if distro == "ubuntu" && (version == r.version || version == r.code || strings.HasPrefix(version, r.version+".")) {
			return plain
		}
		return 2
	}
	low := strings.ToLower(i.Name)
	named := strings.Contains(low, r.version) && (strings.Contains(low, "ubuntu") || distro == "ubuntu") || slices.Contains(words.FindAllString(low, -1), r.code)
	if !named || plain != 0 || distro != "" && distro != "ubuntu" {
		return 2
	}
	return 0
}

// choose is the newest of the images that fit best.
func (r release) choose(all []cloud.Image) *cloud.Image {
	var best *cloud.Image
	score := 2
	for i := range all {
		n := r.fits(all[i])
		if n < score || n < 2 && n == score && all[i].CreatedAt.After(best.CreatedAt) {
			best, score = &all[i], n
		}
	}
	return best
}

func pickImage(all []cloud.Image, want contract.Image, region string) (*cloud.Image, error) {
	at := slices.IndexFunc(releases, func(r release) bool { return r.version == want.Version })
	if at < 0 || !strings.EqualFold(want.OS, "ubuntu") {
		return nil, protocol.Invalid("image", "Flui works with Ubuntu 24.04 and 22.04 on this cloud.")
	}
	if found := releases[at].choose(all); found != nil {
		return found, nil
	}
	return nil, protocol.Invalid("image", "%s", releases[at].absent(region))
}

func (r release) absent(region string) string {
	return fmt.Sprintf("There is no plain Ubuntu %s image in %s. Download %s-server-cloudimg-amd64.img from cloud-images.ubuntu.com and add it under Compute → Images, with the format QCOW2 and the name Ubuntu %s.",
		r.version, region, r.code, r.version)
}
