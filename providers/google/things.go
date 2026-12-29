package google

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"google.golang.org/api/compute/v1"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

const (
	// maxText is what a description holds.
	maxText = 2048
	maxName = 63
	// rangeMark is, on a network, the range Flui asked for: Google gives one
	// only to its parts. placeMark is where something is, for what Google
	// itself keeps in no zone or in no region.
	rangeMark = "flui-range"
	placeMark = "flui-place"
)

// thing is what everything at Google has in common. Its labels are in its
// description, because networks and firewalls have none and the ones of
// servers take small letters only.
type thing struct {
	kind contract.ResourceType
	// id is a number that is never given again, unlike the name.
	id, name, title string
	region, zone    string
	labels          contract.Labels
	made            time.Time
}

func thingOf(kind contract.ResourceType, id uint64, name, description, place, created string) thing {
	t := thing{kind: kind, id: digits(id), name: name, region: regionOf(last(place)), zone: zoneOf(last(place))}
	t.title, t.labels = module.Unmarked(description)
	if len(t.labels) == 0 {
		t.title = name
	}
	if at := t.labels[placeMark]; at != "" && t.region == "" {
		t.region = regionOf(at)
	}
	t.made, _ = time.Parse(time.RFC3339, created)
	return t
}

func (t thing) carries(want contract.Labels) bool { return module.Has(t.labels, want) }

func (t thing) ref() contract.Ref { return contract.Ref{ID: t.id, Location: t.region} }

// shown are the labels without the ones this module keeps for itself.
func (t thing) shown() contract.Labels {
	out := contract.Labels{}
	for k, v := range t.labels {
		if k != rangeMark && k != placeMark {
			out[k] = v
		}
	}
	return out
}

func (t thing) resource() *contract.Resource {
	return &contract.Resource{Ref: t.ref(), Type: t.kind, Name: t.title, Role: t.labels[contract.LabelRole], Key: t.labels[contract.LabelKey], CreatedAt: t.made}
}

func ofServer(s *compute.Instance) thing {
	return thingOf(contract.TypeServer, s.Id, s.Name, s.Description, s.Zone, s.CreationTimestamp)
}

func ofDisk(d *compute.Disk) thing {
	return thingOf(contract.TypeVolume, d.Id, d.Name, d.Description, d.Zone, d.CreationTimestamp)
}

func ofAddress(at *compute.Address) thing {
	return thingOf(contract.TypeAddress, at.Id, at.Name, at.Description, at.Region, at.CreationTimestamp)
}

func ofNetwork(n *compute.Network) thing {
	return thingOf(contract.TypeNetwork, n.Id, n.Name, n.Description, "", n.CreationTimestamp)
}

func ofSubnet(s *compute.Subnetwork) thing {
	return thingOf(contract.TypeSubnet, s.Id, s.Name, s.Description, s.Region, s.CreationTimestamp)
}

func ofWall(f *compute.Firewall) thing {
	return thingOf(contract.TypeFirewall, f.Id, f.Name, f.Description, "", f.CreationTimestamp)
}

func digits(id uint64) string { return strconv.FormatUint(id, 10) }

// last is the name at the end of a link.
func last(link string) string { return link[strings.LastIndexByte(link, '/')+1:] }

// path is a link without the address it starts with, which is not always the
// same for the same thing.
func path(link string) string {
	if _, after, found := strings.Cut(link, "projects/"); found {
		return after
	}
	return link
}

var (
	unnamed = regexp.MustCompile(`[^a-z0-9]+`)
	anID    = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)
	// aLabel is what Google takes as a key or as a value of its own labels.
	aLabel = regexp.MustCompile(`^[a-z0-9_-]{0,63}$`)
)

// named makes a name Google takes out of any. A long one keeps a part drawn
// from the whole, so that two of them do not become the same.
func named(title string, most int) string {
	name := strings.Trim(unnamed.ReplaceAllString(strings.ToLower(title), "-"), "-")
	if name == "" || name[0] < 'a' {
		name = strings.TrimSuffix("flui-"+name, "-")
	}
	if len(name) > most {
		name = strings.TrimRight(name[:most-9], "-") + "-" + hash(title, 8)
	}
	return name
}

// described is the description that carries the labels.
func described(title string, labels contract.Labels, more ...string) (string, error) {
	all := contract.Labels{}
	for k, v := range labels {
		all[k] = v
	}
	for i := 0; i+1 < len(more); i += 2 {
		all[more[i]] = more[i+1]
	}
	return module.Marked(title, all, maxText)
}

// billed are the labels Google can take as they are. They are there to tell
// costs apart in its bill: Flui reads its own from the description.
func billed(labels contract.Labels) map[string]string {
	out := map[string]string{}
	for k, v := range labels {
		if k != "" && k[0] >= 'a' && aLabel.MatchString(k) && aLabel.MatchString(v) {
			out[k] = v
		}
	}
	return out
}

// byID looks for one thing in a list of the whole project, wherever it is. The
// list is not narrowed by Google: nothing found has to mean that it is gone,
// and not that a filter was read in another way.
func byID[T any](ctx context.Context, ref contract.Ref, what string, list func(ctx context.Context) ([]T, error), convert func(T) thing) (T, error) {
	var none T
	_, id := module.Split(ref)
	if !anID.MatchString(id) {
		return none, missing(what)
	}
	all, err := list(ctx)
	if err != nil {
		return none, err
	}
	for _, one := range all {
		if convert(one).id == id {
			return one, nil
		}
	}
	return none, missing(what)
}

// whole refuses a list with a hole in it: what is missing must not read as
// nothing there.
func whole(unreached []string) error {
	if len(unreached) > 0 {
		return protocol.Errorf(protocol.Unavailable, "Google Cloud could not say what is in %s.", last(unreached[0]))
	}
	return nil
}

func sorted[T any](all []T, err error, name func(T) string) ([]T, error) {
	slices.SortStableFunc(all, func(x, y T) int { return strings.Compare(name(x), name(y)) })
	return all, said(err)
}
