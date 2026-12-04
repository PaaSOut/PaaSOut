package providers

import "strings"

// Area is a broad geographic area. Sources report regions in their own words ("nyc", "oregon",
// "fra", "iad", "eu"); providers name theirs differently ("nyc1", "fsn1", "ewr"). Both map
// through an Area, so a new server lands near where the app ran.
type Area string

const (
	USEast       Area = "us-east"
	USCentral    Area = "us-central"
	USWest       Area = "us-west"
	Canada       Area = "ca"
	SouthAmerica Area = "sa"
	EUWest       Area = "eu-west"    // London, Paris, Amsterdam, Dublin
	EUCentral    Area = "eu-central" // Frankfurt, Nuremberg, Falkenstein, Warsaw
	EUNorth      Area = "eu-north"   // Helsinki, Stockholm
	India        Area = "in"
	AsiaSE       Area = "ap-southeast" // Singapore, Jakarta
	AsiaNE       Area = "ap-northeast" // Tokyo, Seoul, Osaka
	Australia    Area = "au"
	Africa       Area = "af"
	Unknown      Area = ""
)

// Areas lists every area, Unknown included.
var Areas = []Area{USEast, USCentral, USWest, Canada, SouthAmerica, EUWest, EUCentral, EUNorth, India, AsiaSE, AsiaNE, Australia, Africa, Unknown}

// areaWords maps substrings of region names to areas; checked in order, first match wins.
var areaWords = []struct {
	words []string
	area  Area
}{
	{[]string{"nyc", "new-york", "newyork", "iad", "ewr", "virginia", "us-east", "useast", "atl", "mia", "bos", "washington", "ashburn", "nj", "us-va"}, USEast},
	{[]string{"ord", "dfw", "chicago", "dallas", "us-central", "uscentral", "ohio", "us-east-2", "hil", "texas", "us-iad"}, USCentral},
	{[]string{"sfo", "sjc", "lax", "sea", "oregon", "us-west", "uswest", "california", "seattle", "los-angeles", "phx", "hio"}, USWest},
	{[]string{"tor", "yyz", "yul", "canada", "ca-central", "montreal", "toronto"}, Canada},
	{[]string{"gru", "sao", "brazil", "sa-east", "scl", "santiago"}, SouthAmerica},
	{[]string{"fra", "frankfurt", "fsn", "nbg", "nuremberg", "falkenstein", "eu-central", "waw", "warsaw", "de-", "germany", "vie", "zrh", "mil", "milan"}, EUCentral},
	{[]string{"hel", "helsinki", "arn", "stockholm", "eu-north", "osl"}, EUNorth},
	{[]string{"lon", "lhr", "london", "ams", "amsterdam", "cdg", "par", "paris", "eu-west", "dub", "dublin", "mad", "madrid", "nl-", "fr-", "uk", "eu"}, EUWest},
	{[]string{"blr", "bom", "maa", "del", "mumbai", "bangalore", "india", "ap-south-1"}, India},
	{[]string{"sgp", "sin", "singapore", "jkt", "jakarta", "ap-southeast-1"}, AsiaSE},
	{[]string{"nrt", "tokyo", "hnd", "icn", "seoul", "osaka", "itm", "ap-northeast"}, AsiaNE},
	{[]string{"syd", "mel", "sydney", "melbourne", "australia", "ap-southeast-2"}, Australia},
	{[]string{"jnb", "johannesburg", "africa"}, Africa},
	{[]string{"us"}, USEast},
}

// AreaOf maps any provider's or PaaS's region name to an Area (Unknown if unrecognised).
func AreaOf(region string) Area {
	r := strings.ToLower(region)
	if r == "" {
		return Unknown
	}
	for _, aw := range areaWords {
		for _, w := range aw.words {
			if strings.Contains(r, w) {
				return aw.area
			}
		}
	}
	return Unknown
}

// Nearest picks a region from a provider's table for an area, falling back by proximity and
// finally to the table's "" entry.
func Nearest(area Area, table map[Area]string) string {
	if r, ok := table[area]; ok {
		return r
	}
	fallback := map[Area][]Area{
		USCentral: {USEast, USWest}, USWest: {USCentral, USEast}, USEast: {USCentral}, Canada: {USEast},
		SouthAmerica: {USEast}, EUNorth: {EUCentral, EUWest}, EUCentral: {EUWest}, EUWest: {EUCentral},
		India: {AsiaSE}, AsiaNE: {AsiaSE}, AsiaSE: {AsiaNE, India}, Australia: {AsiaSE}, Africa: {EUWest, EUCentral},
	}
	for _, a := range fallback[area] {
		if r, ok := table[a]; ok {
			return r
		}
	}
	return table[Unknown]
}
