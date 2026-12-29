package google

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"time"

	"google.golang.org/api/compute/v1"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

type place struct {
	id, name, country, code string
	lat, lon                float64
	// zones are the letters Google documents there.
	zones string
}

const unitedStates = "United States"

// places add to a region what Compute Engine does not say. A region missing
// here still works: it shows its own code. Read from the documentation of
// Google on 2026-12-29.
var places = []place{
	{"europe-west8", "Milan", "Italy", "IT", 45.4642, 9.19, "abc"},
	{"europe-west12", "Turin", "Italy", "IT", 45.0703, 7.6869, "abc"},
	{"europe-west3", "Frankfurt", "Germany", "DE", 50.1109, 8.6821, "abc"},
	{"europe-west10", "Berlin", "Germany", "DE", 52.52, 13.405, "abc"},
	{"europe-west4", "Eemshaven", "Netherlands", "NL", 53.4386, 6.8355, "abc"},
	{"europe-west1", "St. Ghislain", "Belgium", "BE", 50.4489, 3.8187, "bcd"},
	{"europe-west9", "Paris", "France", "FR", 48.8566, 2.3522, "abc"},
	{"europe-west2", "London", "United Kingdom", "GB", 51.5074, -0.1278, "abc"},
	{"europe-west6", "Zurich", "Switzerland", "CH", 47.3769, 8.5417, "abc"},
	{"europe-southwest1", "Madrid", "Spain", "ES", 40.4168, -3.7038, "abc"},
	{"europe-central2", "Warsaw", "Poland", "PL", 52.2297, 21.0122, "abc"},
	{"europe-north1", "Hamina", "Finland", "FI", 60.5693, 27.1878, "abc"},
	{"europe-north2", "Stockholm", "Sweden", "SE", 59.3293, 18.0686, "abc"},
	{"us-central1", "Council Bluffs", unitedStates, "US", 41.2619, -95.8608, "abcf"},
	{"us-east1", "Moncks Corner", unitedStates, "US", 33.1960, -80.0131, "bcd"},
	{"us-east4", "Ashburn", unitedStates, "US", 39.0438, -77.4874, "abc"},
	{"us-east5", "Columbus", unitedStates, "US", 39.9612, -82.9988, "abc"},
	{"us-south1", "Dallas", unitedStates, "US", 32.7767, -96.797, "abc"},
	{"us-west1", "The Dalles", unitedStates, "US", 45.5946, -121.1787, "abc"},
	{"us-west2", "Los Angeles", unitedStates, "US", 34.0522, -118.2437, "abc"},
	{"us-west3", "Salt Lake City", unitedStates, "US", 40.7608, -111.891, "abc"},
	{"us-west4", "Las Vegas", unitedStates, "US", 36.1716, -115.1391, "abc"},
	{"northamerica-northeast1", "Montreal", "Canada", "CA", 45.5017, -73.5673, "abc"},
	{"northamerica-northeast2", "Toronto", "Canada", "CA", 43.6532, -79.3832, "abc"},
	{"northamerica-south1", "Querétaro", "Mexico", "MX", 20.5888, -100.3899, "abc"},
	{"southamerica-east1", "São Paulo", "Brazil", "BR", -23.5505, -46.6333, "abc"},
	{"southamerica-west1", "Santiago", "Chile", "CL", -33.4489, -70.6693, "abc"},
	{"asia-east1", "Changhua", "Taiwan", "TW", 24.0518, 120.5161, "abc"},
	{"asia-east2", "Hong Kong", "Hong Kong", "HK", 22.3193, 114.1694, "abc"},
	{"asia-northeast1", "Tokyo", "Japan", "JP", 35.6762, 139.6503, "abc"},
	{"asia-northeast2", "Osaka", "Japan", "JP", 34.6937, 135.5023, "abc"},
	{"asia-northeast3", "Seoul", "South Korea", "KR", 37.5665, 126.978, "abc"},
	{"asia-south1", "Mumbai", "India", "IN", 19.076, 72.8777, "abc"},
	{"asia-south2", "Delhi", "India", "IN", 28.7041, 77.1025, "abc"},
	{"asia-southeast1", "Singapore", "Singapore", "SG", 1.3521, 103.8198, "abc"},
	{"asia-southeast2", "Jakarta", "Indonesia", "ID", -6.2088, 106.8456, "abc"},
	{"asia-southeast3", "Bangkok", "Thailand", "TH", 13.7563, 100.5018, "abc"},
	{"australia-southeast1", "Sydney", "Australia", "AU", -33.8688, 151.2093, "abc"},
	{"australia-southeast2", "Melbourne", "Australia", "AU", -37.8136, 144.9631, "abc"},
	{"me-west1", "Tel Aviv", "Israel", "IL", 32.0853, 34.7818, "abc"},
	{"me-central1", "Doha", "Qatar", "QA", 25.2854, 51.531, "abc"},
	{"me-central2", "Dammam", "Saudi Arabia", "SA", 26.4207, 50.0888, "abc"},
	{"africa-south1", "Johannesburg", "South Africa", "ZA", -26.2041, 28.0473, "abc"},
}

func (p place) zoneIDs() []string {
	out := []string{}
	for _, letter := range p.zones {
		out = append(out, p.id+"-"+string(letter))
	}
	return out
}

func location(r region) contract.Location {
	out := contract.Location{ID: r.name, Name: r.name, Region: r.name, Available: r.up}
	for i := range places {
		if p := &places[i]; p.id == r.name {
			out.Name, out.Country, out.CountryCode, out.Latitude, out.Longitude = p.name, p.country, p.code, &p.lat, &p.lon
		}
	}
	return out
}

// aZone matches a zone, which is its region and a letter. The ones made for
// graphics have a longer end and are left out.
var aZone = regexp.MustCompile(`^([a-z]+-[a-z]+\d+)-[a-z]$`)

func regionOf(place string) string {
	place = strings.ToLower(strings.TrimSpace(place))
	if m := aZone.FindStringSubmatch(place); m != nil {
		return m[1]
	}
	return place
}

func zoneOf(place string) string {
	if place = strings.ToLower(strings.TrimSpace(place)); aZone.MatchString(place) {
		return place
	}
	return ""
}

type region struct {
	name   string
	up     bool
	zones  []string
	quotas []*compute.Quota
}

var knownRegions module.Remembered[[]region]

func (a account) regions(ctx context.Context) ([]region, error) {
	return knownRegions.Get(a.who, 10*time.Minute, func() ([]region, error) {
		out := []region{}
		err := a.Regions.List(a.project).MaxResults(pageSize).Pages(ctx, func(p *compute.RegionList) error {
			for _, r := range p.Items {
				one := region{name: r.Name, up: r.Status == "UP", quotas: r.Quotas}
				for _, z := range r.Zones {
					if zoneOf(last(z)) != "" {
						one.zones = append(one.zones, last(z))
					}
				}
				slices.Sort(one.zones)
				out = append(out, one)
			}
			return nil
		})
		return sorted(out, err, func(r region) string { return r.name })
	})
}

// resolve reads a location, which is a region or one of its zones.
func (a account) resolve(ctx context.Context, field, place string) (region, string, error) {
	all, err := a.regions(ctx)
	if err != nil {
		return region{}, "", err
	}
	name, zone := regionOf(place), zoneOf(place)
	for _, r := range all {
		if r.name != name {
			continue
		}
		if zone != "" && !slices.Contains(r.zones, zone) {
			return r, "", protocol.Invalid(field, "%s has no zone %s. It has %s.", name, zone, strings.Join(r.zones, ", "))
		}
		return r, zone, nil
	}
	return region{}, "", protocol.Invalid(field, "%q is not a region this project of Google Cloud can use.", place)
}
