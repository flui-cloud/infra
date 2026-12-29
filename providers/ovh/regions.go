package ovh

import (
	"regexp"
	"slices"
	"strings"

	"github.com/flui-cloud/infra/contract"
	"github.com/flui-cloud/infra/openstack"
	"github.com/flui-cloud/infra/protocol"
)

type city struct {
	name, country, code string
	lat, lon            float64
}

// cities add to a region what the provider does not say. A region missing here
// still works: it shows its own code.
var cities = map[string]city{
	"GRA":          {"Gravelines", "France", "FR", 50.9871, 2.1255},
	"SBG":          {"Strasbourg", "France", "FR", 48.5734, 7.7521},
	"RBX-A":        {"Roubaix", "France", "FR", 50.6942, 3.1746},
	"EU-WEST-PAR":  {"Paris", "France", "FR", 48.8566, 2.3522},
	"EU-SOUTH-MIL": {"Milan", "Italy", "IT", 45.4642, 9.19},
	"DE":           {"Frankfurt", "Germany", "DE", 50.1109, 8.6821},
	"UK":           {"London", "United Kingdom", "GB", 51.5074, -0.1278},
	"WAW":          {"Warsaw", "Poland", "PL", 52.2297, 21.0122},
	"BHS":          {"Beauharnois", "Canada", "CA", 45.3151, -73.8779},
	"SGP":          {"Singapore", "Singapore", "SG", 1.3521, 103.8198},
	"SYD":          {"Sydney", "Australia", "AU", -33.8688, 151.2093},
}

// listed are the locations shown before an account is connected.
var listed = []string{"GRA", "SBG", "DE", "UK", "WAW", "BHS", "SGP", "SYD"}

// measured are the regions with three zones Flui has timed itself.
var measured = []string{"eu-west-par", "eu-south-mil"}

var (
	numbered  = regexp.MustCompile(`^([A-Za-z]+)\d+$`)
	threeZone = regexp.MustCompile(`^[a-z]+-[a-z]+-[a-z]+$`)
	oneZone   = regexp.MustCompile(`^([a-z]+-[a-z]+-[a-z]+)-[a-z]$`)
)

// code is the location a region belongs to: GRA11 is in GRA.
func code(region string) string {
	if m := numbered.FindStringSubmatch(region); m != nil {
		region = m[1]
	}
	return strings.ToUpper(region)
}

// zoneOf is the zone a location names, or nothing.
func zoneOf(location string) string {
	if low := strings.ToLower(strings.TrimSpace(location)); oneZone.MatchString(low) {
		return low
	}
	return ""
}

func zonesOf(region string) []string {
	low := strings.ToLower(region)
	if !threeZone.MatchString(low) {
		return nil
	}
	return []string{low + "-a", low + "-b", low + "-c"}
}

func location(region string) contract.Location {
	l := contract.Location{ID: code(region), Name: code(region), Available: true}
	if zonesOf(region) != nil {
		l.Region = strings.ToLower(region)
	}
	if c, ok := cities[l.ID]; ok {
		l.Name, l.Country, l.CountryCode, l.Latitude, l.Longitude = c.name, c.country, c.code, &c.lat, &c.lon
	}
	return l
}

// usable are the regions where a server, its network and its volumes can all be.
func usable(s *openstack.Session) []string {
	networks, volumes := s.Regions(openstack.Network), s.Regions(openstack.BlockStorage)
	return slices.DeleteFunc(s.Regions(openstack.Compute), func(r string) bool {
		return !slices.Contains(networks, r) || !slices.Contains(volumes, r)
	})
}

// resolve turns what a person chose into a region of this account.
func resolve(s *openstack.Session, where string) (string, error) {
	where = strings.TrimSpace(where)
	if m := oneZone.FindStringSubmatch(strings.ToLower(where)); m != nil {
		where = m[1]
	}
	if where == "" {
		return "", protocol.Invalid("location", "Choose a location.")
	}
	all := usable(s)
	for _, r := range all {
		if strings.EqualFold(r, where) {
			return r, nil
		}
	}
	for _, r := range all {
		if code(r) == code(where) {
			return r, nil
		}
	}
	return "", protocol.Invalid("location", "This OVHcloud account cannot use %s.", where)
}
