package oracle

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/oracle/oci-go-sdk/v65/identity"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/module"
	"github.com/flui-cloud/infra/protocol"
)

type place struct {
	id, name, country, code string
	lat, lon                float64
	// zones are how many Oracle documents there.
	zones int
}

const unitedStates = "United States"

// places add to a region what Oracle does not say. A region missing here still
// works: it shows its own code.
var places = []place{
	{"eu-milan-1", "Milan", "Italy", "IT", 45.4642, 9.19, 1},
	{"eu-turin-1", "Turin", "Italy", "IT", 45.0703, 7.6869, 1},
	{"eu-frankfurt-1", "Frankfurt", "Germany", "DE", 50.1109, 8.6821, 3},
	{"eu-amsterdam-1", "Amsterdam", "Netherlands", "NL", 52.3676, 4.9041, 1},
	{"eu-paris-1", "Paris", "France", "FR", 48.8566, 2.3522, 1},
	{"eu-marseille-1", "Marseille", "France", "FR", 43.2965, 5.3698, 1},
	{"eu-madrid-1", "Madrid", "Spain", "ES", 40.4168, -3.7038, 1},
	{"eu-madrid-3", "Madrid 3", "Spain", "ES", 40.4168, -3.7038, 1},
	{"eu-stockholm-1", "Stockholm", "Sweden", "SE", 59.3293, 18.0686, 1},
	{"eu-zurich-1", "Zurich", "Switzerland", "CH", 47.3769, 8.5417, 1},
	{"uk-london-1", "London", "United Kingdom", "GB", 51.5074, -0.1278, 3},
	{"uk-cardiff-1", "Newport", "United Kingdom", "GB", 51.5842, -2.9977, 1},
	{"us-ashburn-1", "Ashburn", unitedStates, "US", 39.0438, -77.4874, 3},
	{"us-phoenix-1", "Phoenix", unitedStates, "US", 33.4484, -112.074, 3},
	{"us-chicago-1", "Chicago", unitedStates, "US", 41.8781, -87.6298, 1},
	{"us-sanjose-1", "San Jose", unitedStates, "US", 37.3382, -121.8863, 1},
	{"us-saltlake-2", "Salt Lake City", unitedStates, "US", 40.7608, -111.891, 1},
	{"ca-toronto-1", "Toronto", "Canada", "CA", 43.6532, -79.3832, 1},
	{"ca-montreal-1", "Montreal", "Canada", "CA", 45.5017, -73.5673, 1},
	{"mx-queretaro-1", "Querétaro", "Mexico", "MX", 20.5888, -100.3899, 1},
	{"mx-monterrey-1", "Monterrey", "Mexico", "MX", 25.6866, -100.3161, 1},
	{"sa-saopaulo-1", "São Paulo", "Brazil", "BR", -23.5505, -46.6333, 1},
	{"sa-vinhedo-1", "Vinhedo", "Brazil", "BR", -23.0302, -46.9753, 1},
	{"sa-santiago-1", "Santiago", "Chile", "CL", -33.4489, -70.6693, 1},
	{"sa-valparaiso-1", "Valparaíso", "Chile", "CL", -33.0472, -71.6127, 1},
	{"sa-bogota-1", "Bogotá", "Colombia", "CO", 4.711, -74.0721, 1},
	{"ap-tokyo-1", "Tokyo", "Japan", "JP", 35.6762, 139.6503, 1},
	{"ap-osaka-1", "Osaka", "Japan", "JP", 34.6937, 135.5023, 1},
	{"ap-seoul-1", "Seoul", "South Korea", "KR", 37.5665, 126.978, 1},
	{"ap-chuncheon-1", "Chuncheon", "South Korea", "KR", 37.8813, 127.7298, 1},
	{"ap-mumbai-1", "Mumbai", "India", "IN", 19.076, 72.8777, 1},
	{"ap-hyderabad-1", "Hyderabad", "India", "IN", 17.385, 78.4867, 1},
	{"ap-delhi-1", "Delhi", "India", "IN", 28.7041, 77.1025, 1},
	{"ap-singapore-1", "Singapore", "Singapore", "SG", 1.3521, 103.8198, 1},
	{"ap-singapore-2", "Singapore 2", "Singapore", "SG", 1.3521, 103.8198, 1},
	{"ap-kulai-2", "Kulai", "Malaysia", "MY", 1.6561, 103.6032, 1},
	{"ap-batam-1", "Batam", "Indonesia", "ID", 1.0456, 104.0305, 1},
	{"ap-sydney-1", "Sydney", "Australia", "AU", -33.8688, 151.2093, 1},
	{"ap-melbourne-1", "Melbourne", "Australia", "AU", -37.8136, 144.9631, 1},
	{"me-dubai-1", "Dubai", "United Arab Emirates", "AE", 25.2048, 55.2708, 1},
	{"me-abudhabi-1", "Abu Dhabi", "United Arab Emirates", "AE", 24.4539, 54.3773, 1},
	{"me-jeddah-1", "Jeddah", "Saudi Arabia", "SA", 21.4858, 39.1925, 1},
	{"me-riyadh-1", "Riyadh", "Saudi Arabia", "SA", 24.7136, 46.6753, 1},
	{"il-jerusalem-1", "Jerusalem", "Israel", "IL", 31.7683, 35.2137, 1},
	{"af-johannesburg-1", "Johannesburg", "South Africa", "ZA", -26.2041, 28.0473, 1},
	{"af-casablanca-1", "Casablanca", "Morocco", "MA", 33.5731, -7.5898, 1},
	{"af-nairobi-1", "Nairobi", "Kenya", "KE", -1.2921, 36.8219, 1},
}

func (p place) zoneIDs() []string {
	out := []string{}
	for n := range p.zones {
		out = append(out, p.id+"-ad-"+string(rune('1'+n)))
	}
	return out
}

func location(name string) contract.Location {
	out := contract.Location{ID: name, Name: name, Region: name, Available: true}
	for i := range places {
		if p := &places[i]; p.id == name {
			out.Name, out.Country, out.CountryCode, out.Latitude, out.Longitude = p.name, p.country, p.code, &p.lat, &p.lon
		}
	}
	return out
}

// aZone matches a zone, which is its region and a number.
var aZone = regexp.MustCompile(`^([a-z]+(?:-[a-z]+)+-\d+)-ad-\d+$`)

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

// short is a zone without what Oracle puts before it, which is another for
// every tenancy: "Uocm:EU-FRANKFURT-1-AD-1".
func short(name string) string {
	return strings.ToLower(name[strings.LastIndexByte(name, ':')+1:])
}

// opened is a region this account has, with the names of its zones.
type opened struct {
	name  string
	home  bool
	zones map[string]string
}

func (o opened) zoneIDs() []string {
	out := []string{}
	for z := range o.zones {
		out = append(out, z)
	}
	slices.Sort(out)
	return out
}

var openRegions module.Remembered[[]opened]

// opened are the regions this account signed up for. A user that may not list
// them is refused: what is in the others would read as not there.
func (a account) opened(ctx context.Context) ([]opened, error) {
	return openRegions.Get(a.who, 10*time.Minute, func() ([]opened, error) {
		home, err := a.in(a.home)
		if err != nil {
			return nil, err
		}
		answer, err := home.identity.ListRegionSubscriptions(ctx, identity.ListRegionSubscriptionsRequest{TenancyId: &a.tenancy})
		names, isHome := []string{}, map[string]bool{}
		for _, s := range answer.Items {
			if name := strings.ToLower(value(s.RegionName)); s.Status == identity.RegionSubscriptionStatusReady && name != "" {
				names = append(names, name)
				isHome[name] = value(s.IsHomeRegion)
			}
		}
		if err = said(err); protocol.Is(err, protocol.NotFound) {
			err = protocol.Errorf(protocol.PermissionDenied, noRegions)
		}
		if err != nil {
			return nil, err
		}
		slices.Sort(names)
		return module.Everywhere(ctx, names, func(ctx context.Context, name string) (opened, error) {
			zones, err := a.zonesIn(ctx, name)
			return opened{name: name, home: isHome[name], zones: zones}, err
		})
	})
}

// zonesIn are the zones of a region, with the name each account has for them.
func (a account) zonesIn(ctx context.Context, name string) (map[string]string, error) {
	r, err := a.in(name)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	answer, err := r.identity.ListAvailabilityDomains(ctx, identity.ListAvailabilityDomainsRequest{CompartmentId: &a.compartment})
	for _, d := range answer.Items {
		out[short(value(d.Name))] = value(d.Name)
	}
	if err = said(err); protocol.Is(err, protocol.NotFound) {
		err = protocol.Errorf(protocol.PermissionDenied, noPolicy)
	}
	return out, err
}

// resolve reads a location, which is a region or one of its zones.
func (a account) resolve(ctx context.Context, field, place string) (region, opened, string, error) {
	all, err := a.opened(ctx)
	if err != nil {
		return region{}, opened{}, "", err
	}
	name, zone := regionOf(place), zoneOf(place)
	for _, o := range all {
		if o.name != name {
			continue
		}
		if zone != "" && o.zones[zone] == "" {
			return region{}, o, "", protocol.Invalid(field, "%s has no zone %s. It has %s.", name, zone, strings.Join(o.zoneIDs(), ", "))
		}
		r, err := a.in(name)
		return r, o, zone, err
	}
	return region{}, opened{}, "", protocol.Invalid(field, "%q is not a region this account of Oracle Cloud has. Regions are added in its console, under Region Management.", place)
}

// everywhere reads all the regions of the account.
func everywhere[T any](ctx context.Context, a account, read func(ctx context.Context, r region) ([]T, error)) ([]T, error) {
	all, err := a.opened(ctx)
	if err != nil {
		return nil, err
	}
	names := []string{}
	for _, o := range all {
		names = append(names, o.name)
	}
	found, err := module.Everywhere(ctx, names, func(ctx context.Context, name string) ([]T, error) {
		r, err := a.in(name)
		if err != nil {
			return nil, err
		}
		return read(ctx, r)
	})
	return slices.Concat(found...), err
}

// where finds one thing by its id, in its region when that is known. It reads
// a list, because Oracle answers the same to who may not look and to who looks
// for what is not there: only a list tells them apart.
func where[T any](ctx context.Context, a account, ref contract.Ref, what string, list func(ctx context.Context, r region) ([]T, error), id func(T) *string) (T, region, error) {
	var none T
	at, wanted := module.Split(ref)
	if !anOCID.MatchString(wanted) {
		return none, region{}, missing(what)
	}
	all, err := a.opened(ctx)
	if err != nil {
		return none, region{}, err
	}
	names := []string{}
	for _, o := range all {
		names = append(names, o.name)
	}
	names = module.Search(names, at)
	if aRegion.MatchString(at) {
		// Even one the account does not list any more: looking elsewhere would
		// find nothing, and that would read as gone.
		names = []string{at}
	}
	found, name, err := module.Locate(ctx, names, func(ctx context.Context, name string) (T, error) {
		r, err := a.in(name)
		if err != nil {
			return none, err
		}
		all, err := list(ctx, r)
		for _, one := range all {
			if value(id(one)) == wanted {
				return one, nil
			}
		}
		if err == nil {
			err = missing(what)
		}
		return none, err
	})
	if err != nil {
		return none, region{}, err
	}
	if name == "" {
		return none, region{}, missing(what)
	}
	r, err := a.in(name)
	return found, r, err
}
