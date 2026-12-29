package vultr

type known struct {
	id, city, country, code string
	lat, lon                float64
}

const unitedStates = "United States"

// places are only names and points on the map: which of them can be used is
// asked to Vultr.
var places = []known{
	{"ams", "Amsterdam", "Netherlands", "NL", 52.3676, 4.9041},
	{"atl", "Atlanta", unitedStates, "US", 33.7490, -84.3880},
	{"blr", "Bangalore", "India", "IN", 12.9716, 77.5946},
	{"bom", "Mumbai", "India", "IN", 19.0760, 72.8777},
	{"cdg", "Paris", "France", "FR", 48.8566, 2.3522},
	{"del", "Delhi NCR", "India", "IN", 28.7041, 77.1025},
	{"dfw", "Dallas", unitedStates, "US", 32.7767, -96.7970},
	{"ewr", "New Jersey", unitedStates, "US", 40.7357, -74.1724},
	{"fra", "Frankfurt", "Germany", "DE", 50.1109, 8.6821},
	{"hnl", "Honolulu", unitedStates, "US", 21.3069, -157.8583},
	{"icn", "Seoul", "South Korea", "KR", 37.5665, 126.9780},
	{"itm", "Osaka", "Japan", "JP", 34.6937, 135.5023},
	{"jnb", "Johannesburg", "South Africa", "ZA", -26.2041, 28.0473},
	{"lax", "Los Angeles", unitedStates, "US", 34.0522, -118.2437},
	{"lhr", "London", "United Kingdom", "GB", 51.5074, -0.1278},
	{"mad", "Madrid", "Spain", "ES", 40.4168, -3.7038},
	{"man", "Manchester", "United Kingdom", "GB", 53.4808, -2.2426},
	{"mel", "Melbourne", "Australia", "AU", -37.8136, 144.9631},
	{"mex", "Mexico City", "Mexico", "MX", 19.4326, -99.1332},
	{"mia", "Miami", unitedStates, "US", 25.7617, -80.1918},
	{"mxp", "Milan", "Italy", "IT", 45.4642, 9.1900},
	{"nrt", "Tokyo", "Japan", "JP", 35.6762, 139.6503},
	{"ord", "Chicago", unitedStates, "US", 41.8781, -87.6298},
	{"sao", "São Paulo", "Brazil", "BR", -23.5558, -46.6396},
	{"scl", "Santiago", "Chile", "CL", -33.4489, -70.6693},
	{"sea", "Seattle", unitedStates, "US", 47.6062, -122.3321},
	{"sgp", "Singapore", "Singapore", "SG", 1.3521, 103.8198},
	{"sjc", "Silicon Valley", unitedStates, "US", 37.3382, -121.8863},
	{"sto", "Stockholm", "Sweden", "SE", 59.3293, 18.0686},
	{"syd", "Sydney", "Australia", "AU", -33.8688, 151.2093},
	{"tlv", "Tel Aviv", "Israel", "IL", 32.0853, 34.7818},
	{"waw", "Warsaw", "Poland", "PL", 52.2297, 21.0122},
	{"yto", "Toronto", "Canada", "CA", 43.6532, -79.3832},
}

func placed(id string) *known {
	for i := range places {
		if places[i].id == id {
			return &places[i]
		}
	}
	return nil
}
