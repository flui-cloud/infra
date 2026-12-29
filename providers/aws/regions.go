package aws

import "github.com/flui-cloud/infra/contract"

type place struct {
	id, name, country, code string
	lat, lon                float64
	// zones are the letters every account has seen there. A region with none is
	// shown, but not offered for three zones.
	zones string
}

const unitedStates = "United States"

// places add to a region what EC2 does not say. A region missing here still
// works: it shows its own code. Zones read from AWS on 2026-12-29.
var places = []place{
	{"eu-south-1", "Milan", "Italy", "IT", 45.4642, 9.19, "abc"},
	{"eu-central-1", "Frankfurt", "Germany", "DE", 50.1109, 8.6821, "abc"},
	{"eu-west-3", "Paris", "France", "FR", 48.8566, 2.3522, "abc"},
	{"eu-west-1", "Dublin", "Ireland", "IE", 53.3498, -6.2603, "abc"},
	{"eu-west-2", "London", "United Kingdom", "GB", 51.5074, -0.1278, "abc"},
	{"eu-north-1", "Stockholm", "Sweden", "SE", 59.3293, 18.0686, "abc"},
	{"eu-south-2", "Zaragoza", "Spain", "ES", 41.6488, -0.8891, ""},
	{"eu-central-2", "Zurich", "Switzerland", "CH", 47.3769, 8.5417, ""},
	{"us-east-1", "Northern Virginia", unitedStates, "US", 38.9519, -77.448, "abc"},
	{"us-east-2", "Columbus", unitedStates, "US", 39.9612, -82.9988, "abc"},
	{"us-west-1", "San Francisco", unitedStates, "US", 37.7749, -122.4194, ""},
	{"us-west-2", "Portland", unitedStates, "US", 45.5152, -122.6784, "abc"},
	{"ca-central-1", "Montreal", "Canada", "CA", 45.5017, -73.5673, "abd"},
	{"sa-east-1", "São Paulo", "Brazil", "BR", -23.5505, -46.6333, "abc"},
	{"ap-south-1", "Mumbai", "India", "IN", 19.076, 72.8777, "abc"},
	{"ap-southeast-1", "Singapore", "Singapore", "SG", 1.3521, 103.8198, "abc"},
	{"ap-southeast-2", "Sydney", "Australia", "AU", -33.8688, 151.2093, "abc"},
	{"ap-northeast-1", "Tokyo", "Japan", "JP", 35.6762, 139.6503, "acd"},
	{"ap-northeast-2", "Seoul", "South Korea", "KR", 37.5665, 126.978, "abc"},
	{"ap-northeast-3", "Osaka", "Japan", "JP", 34.6937, 135.5023, "abc"},
	{"af-south-1", "Cape Town", "South Africa", "ZA", -33.9249, 18.4241, ""},
	{"me-south-1", "Manama", "Bahrain", "BH", 26.2285, 50.586, ""},
	{"me-central-1", "Dubai", "United Arab Emirates", "AE", 25.2048, 55.2708, ""},
	{"ap-east-1", "Hong Kong", "Hong Kong", "HK", 22.3193, 114.1694, ""},
	{"ap-south-2", "Hyderabad", "India", "IN", 17.385, 78.4867, ""},
	{"ap-southeast-3", "Jakarta", "Indonesia", "ID", -6.2088, 106.8456, ""},
	{"ap-southeast-4", "Melbourne", "Australia", "AU", -37.8136, 144.9631, ""},
}

func (p place) zoneIDs() []string {
	out := []string{}
	for _, letter := range p.zones {
		out = append(out, p.id+string(letter))
	}
	return out
}

func location(region string) contract.Location {
	for _, p := range places {
		if p.id == region {
			return contract.Location{ID: region, Name: p.name, Region: region, Country: p.country, CountryCode: p.code,
				Latitude: &p.lat, Longitude: &p.lon, Available: true}
		}
	}
	return contract.Location{ID: region, Name: region, Region: region, Available: true}
}
