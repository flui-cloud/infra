package azure

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/resources/armsubscriptions/v2"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

type place struct {
	id, name, country, code string
	lat, lon                float64
	// zoned is a region Azure documents three zones for.
	zoned bool
}

const unitedStates = "United States"

// places add to a region what Azure does not say. A region missing here still
// works: it shows the name Azure gives it.
var places = []place{
	{"italynorth", "Milan", "Italy", "IT", 45.4642, 9.19, true},
	{"germanywestcentral", "Frankfurt", "Germany", "DE", 50.1109, 8.6821, true},
	{"westeurope", "Amsterdam", "Netherlands", "NL", 52.3676, 4.9041, true},
	{"northeurope", "Dublin", "Ireland", "IE", 53.3498, -6.2603, true},
	{"francecentral", "Paris", "France", "FR", 48.8566, 2.3522, true},
	{"spaincentral", "Madrid", "Spain", "ES", 40.4168, -3.7038, true},
	{"swedencentral", "Gävle", "Sweden", "SE", 60.6749, 17.1413, true},
	{"switzerlandnorth", "Zurich", "Switzerland", "CH", 47.3769, 8.5417, true},
	{"norwayeast", "Oslo", "Norway", "NO", 59.9139, 10.7522, true},
	{"polandcentral", "Warsaw", "Poland", "PL", 52.2297, 21.0122, true},
	{"austriaeast", "Vienna", "Austria", "AT", 48.2082, 16.3738, true},
	{"belgiumcentral", "Brussels", "Belgium", "BE", 50.8503, 4.3517, true},
	{"uksouth", "London", "United Kingdom", "GB", 51.5074, -0.1278, true},
	{"ukwest", "Cardiff", "United Kingdom", "GB", 51.4816, -3.1791, false},
	{"eastus", "Virginia", unitedStates, "US", 37.3719, -79.8164, true},
	{"eastus2", "Virginia 2", unitedStates, "US", 36.6681, -78.3889, true},
	{"centralus", "Iowa", unitedStates, "US", 41.5908, -93.6208, true},
	{"southcentralus", "Texas", unitedStates, "US", 29.4167, -98.5, true},
	{"northcentralus", "Illinois", unitedStates, "US", 41.8819, -87.6278, false},
	{"westus", "California", unitedStates, "US", 37.783, -122.417, false},
	{"westus2", "Washington", unitedStates, "US", 47.233, -119.852, true},
	{"westus3", "Phoenix", unitedStates, "US", 33.4484, -112.074, true},
	{"westcentralus", "Wyoming", unitedStates, "US", 40.89, -110.234, false},
	{"canadacentral", "Toronto", "Canada", "CA", 43.6532, -79.3832, true},
	{"canadaeast", "Quebec City", "Canada", "CA", 46.817, -71.217, false},
	{"mexicocentral", "Querétaro", "Mexico", "MX", 20.5888, -100.3899, true},
	{"brazilsouth", "São Paulo", "Brazil", "BR", -23.5505, -46.6333, true},
	{"chilecentral", "Santiago", "Chile", "CL", -33.4489, -70.6693, true},
	{"japaneast", "Tokyo", "Japan", "JP", 35.6762, 139.6503, true},
	{"japanwest", "Osaka", "Japan", "JP", 34.6937, 135.5023, true},
	{"koreacentral", "Seoul", "South Korea", "KR", 37.5665, 126.978, true},
	{"eastasia", "Hong Kong", "Hong Kong", "HK", 22.3193, 114.1694, true},
	{"southeastasia", "Singapore", "Singapore", "SG", 1.3521, 103.8198, true},
	{"malaysiawest", "Kuala Lumpur", "Malaysia", "MY", 3.139, 101.6869, true},
	{"indonesiacentral", "Jakarta", "Indonesia", "ID", -6.2088, 106.8456, true},
	{"centralindia", "Pune", "India", "IN", 18.5204, 73.8567, true},
	{"southindia", "Chennai", "India", "IN", 13.0827, 80.2707, false},
	{"australiaeast", "Sydney", "Australia", "AU", -33.8688, 151.2093, true},
	{"australiasoutheast", "Melbourne", "Australia", "AU", -37.8136, 144.9631, false},
	{"newzealandnorth", "Auckland", "New Zealand", "NZ", -36.8485, 174.7633, true},
	{"uaenorth", "Dubai", "United Arab Emirates", "AE", 25.2048, 55.2708, true},
	{"qatarcentral", "Doha", "Qatar", "QA", 25.2854, 51.531, true},
	{"israelcentral", "Tel Aviv", "Israel", "IL", 32.0853, 34.7818, true},
	{"southafricanorth", "Johannesburg", "South Africa", "ZA", -26.2041, 28.0473, true},
	{"southafricawest", "Cape Town", "South Africa", "ZA", -34.0757, 18.8433, false},
	{"denmarkeast", "Copenhagen", "Denmark", "DK", 55.6759, 12.5655, true},
	{"germanynorth", "Berlin", "Germany", "DE", 53.0736, 8.8064, false},
	{"francesouth", "Marseille", "France", "FR", 43.8345, 2.1972, false},
	{"norwaywest", "Stavanger", "Norway", "NO", 58.97, 5.7331, false},
	{"switzerlandwest", "Geneva", "Switzerland", "CH", 46.2044, 6.1432, false},
	{"brazilsoutheast", "Rio de Janeiro", "Brazil", "BR", -22.9028, -43.2075, false},
	{"australiacentral", "Canberra", "Australia", "AU", -35.3075, 149.1244, false},
	{"australiacentral2", "Canberra 2", "Australia", "AU", -35.3075, 149.1244, false},
	{"koreasouth", "Busan", "South Korea", "KR", 35.1796, 129.0756, false},
	{"taiwannorth", "Taipei", "Taiwan", "TW", 25.0175, 121.3663, true},
	{"southeastasia3", "Johor", "Malaysia", "MY", 1.6238, 103.6302, true},
	{"indiasouthcentral", "Hyderabad", "India", "IN", 17.366, 78.476, true},
	{"westindia", "Mumbai", "India", "IN", 19.088, 72.868, false},
	{"jioindiacentral", "Nagpur", "India", "IN", 21.1466, 79.0889, false},
	{"jioindiawest", "Jamnagar", "India", "IN", 22.4707, 70.0577, false},
	{"uaecentral", "Abu Dhabi", "United Arab Emirates", "AE", 24.4667, 54.3667, false},
}

func (p place) zoneIDs() []string {
	out := []string{}
	for n := range 3 {
		if p.zoned {
			out = append(out, p.id+"-"+strconv.Itoa(n+1))
		}
	}
	return out
}

// aZone matches a zone, which is its region and a number. Azure itself calls
// it by the number only.
var aZone = regexp.MustCompile(`^([a-z][a-z0-9]+)-([1-9])$`)

func regionOf(place string) string {
	place = strings.ReplaceAll(strings.ToLower(strings.TrimSpace(place)), " ", "")
	if m := aZone.FindStringSubmatch(place); m != nil {
		return m[1]
	}
	return place
}

func numberOf(place string) string {
	if m := aZone.FindStringSubmatch(strings.ToLower(strings.TrimSpace(place))); m != nil {
		return m[2]
	}
	return ""
}

// zoneOf is a zone of Azure the way this module calls it.
func zoneOf(region string, zones []*string) string {
	if len(zones) != 1 || value(zones[0]) == "" {
		return ""
	}
	return region + "-" + value(zones[0])
}

type opened struct {
	name, title string
	zones       []string
}

func (o opened) location() contract.Location {
	out := contract.Location{ID: o.name, Name: o.title, Region: o.name, Available: true}
	for i := range places {
		if p := &places[i]; p.id == o.name {
			out.Name, out.Country, out.CountryCode, out.Latitude, out.Longitude = p.name, p.country, p.code, &p.lat, &p.lon
		}
	}
	return out
}

var openRegions module.Remembered[[]opened]

// opened are the regions this subscription can use.
func (a account) opened(ctx context.Context) ([]opened, error) {
	return openRegions.Get(a.who, time.Hour, func() ([]opened, error) {
		all, err := listed(ctx, a.about.NewListLocationsPager(a.subscription, nil), func(p armsubscriptions.ClientListLocationsResponse) []*armsubscriptions.Location { return p.Value })
		out := []opened{}
		for _, l := range all {
			// The others are groups of regions, and Azure's own test places.
			if m := orNew(l.Metadata); value(m.RegionType) != armsubscriptions.RegionTypePhysical || strings.Contains(value(l.Name), "euap") || strings.HasSuffix(value(l.Name), "stg") {
				continue
			}
			o := opened{name: strings.ToLower(value(l.Name)), title: value(l.DisplayName)}
			for _, z := range l.AvailabilityZoneMappings {
				o.zones = append(o.zones, o.name+"-"+value(z.LogicalZone))
			}
			slices.Sort(o.zones)
			out = append(out, o)
		}
		slices.SortFunc(out, func(x, y opened) int { return strings.Compare(x.name, y.name) })
		return out, err
	})
}

// resolve reads a location, which is a region or one of its zones.
func (a account) resolve(ctx context.Context, field, place string) (opened, string, error) {
	all, err := a.opened(ctx)
	if err != nil {
		return opened{}, "", err
	}
	name, zone := regionOf(place), numberOf(place)
	for _, o := range all {
		if o.name != name {
			continue
		}
		if zone != "" && !slices.Contains(o.zones, name+"-"+zone) {
			if len(o.zones) == 0 {
				return o, "", protocol.Invalid(field, "%s has no zones.", name)
			}
			return o, "", protocol.Invalid(field, "%s has no zone %s. It has %s.", name, place, strings.Join(o.zones, ", "))
		}
		return o, zone, nil
	}
	return opened{}, "", protocol.Invalid(field, "%q is not a region this subscription of Azure can use.", place)
}
