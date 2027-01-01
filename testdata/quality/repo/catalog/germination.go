package catalog

// shelfYears is how long seed of a species stays good when kept cool and dry.
var shelfYears = map[string]int{"onion": 1, "parsnip": 1, "bean": 3, "tomato": 4, "cucumber": 5}

const defaultShelfYears = 2

// TooOld says whether a packet should be test-sown before it is lent out.
func TooOld(p Packet, thisYear int) bool {
	years, ok := shelfYears[p.Species]
	if !ok {
		years = defaultShelfYears
	}
	return thisYear-p.Year > years
}
