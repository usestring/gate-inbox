package sessioncost

import "strings"

// Family is a Claude model family. A subscription's 7-day quota does not
// drain at the same rate per list-price dollar for every family, so dollars
// convert to seat-weeks family by family.
type Family int

const (
	Opus Family = iota
	Fable
	Sonnet
	Haiku
	// Other is every model outside the named families.
	Other
	families
)

var familyNames = [families]string{"opus", "fable", "sonnet", "haiku", "other"}

func (f Family) String() string { return familyNames[f] }

// FamilyOf is the family of a model id, by substring. Mythos is Fable under
// another name.
func FamilyOf(model string) Family {
	m := strings.ToLower(model)
	switch {
	case strings.Contains(m, "opus"):
		return Opus
	case strings.Contains(m, "fable"), strings.Contains(m, "mythos"):
		return Fable
	case strings.Contains(m, "sonnet"):
		return Sonnet
	case strings.Contains(m, "haiku"):
		return Haiku
	}
	return Other
}

// FamilyNamed is the family a config key names.
func FamilyNamed(name string) (Family, bool) {
	for f, n := range familyNames {
		if strings.EqualFold(strings.TrimSpace(name), n) {
			return Family(f), true
		}
	}
	return 0, false
}

// SeatWeek is the dollars at API list price that fill one Claude
// subscription seat's 7-day window, by family: a session that spent a
// family's SeatWeek dollars has used a whole seat's week.
type SeatWeek [families]float64

// DefaultSeatWeek is an estimate, measured in December 2026 from how far the
// 7-day meter of a set of Claude subscription seats rose against the
// list-price dollars they served, by family. Opus and Fable were measured
// ($2,955 and $1,507, each within about 6%); Sonnet and Haiku were too small
// a share of that use to measure and take the blended figure of the mix,
// $2,400. Other takes the lowest measured value, so an unrecognised model
// never reads as using less of a seat than a measured one would. A seat on
// another plan, or a provider that changes how it meters a family, moves
// these: [cost] seat_week_usd in config.toml replaces them.
var DefaultSeatWeek = SeatWeek{
	Opus:   2950,
	Fable:  1500,
	Sonnet: 2400,
	Haiku:  2400,
	Other:  1500,
}

// WithOverrides is s with each family the map names set to its value. A key
// that names no family, or a value that is not positive, is skipped; config
// validation refuses both before they get here.
func (s SeatWeek) WithOverrides(usd map[string]float64) SeatWeek {
	for name, v := range usd {
		if f, ok := FamilyNamed(name); ok && v > 0 {
			s[f] = v
		}
	}
	return s
}
