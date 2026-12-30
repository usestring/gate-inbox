package ui

import (
	"fmt"
	"math"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
)

// A phone SSH client is usually a 256-colour terminal: Termius sends no
// COLORTERM, and a tmux attach from it reports 256 colours. Bubble Tea then
// rounds every colour to the 256-colour palette channel by channel, and the
// frame's tones are close together on purpose (the rail one step above the
// backdrop, the selection one step above the rail), so several themes lost the
// selected row into the rail, and a near-grey tone rounded to the navy #00005f.
// The cursor row is the phone's only focus cue, so the tones are picked from
// the palette here, by perceived distance, and kept apart.

// outputProfile is the colour depth of the terminal the board writes to, as
// Bubble Tea reports it. Until a report arrives it is truecolor, which is what
// every tone was designed for.
var outputProfile = colorprofile.TrueColor

// lowColour reports whether the terminal shows fewer than 24-bit colours.
func lowColour() bool { return outputProfile < colorprofile.TrueColor }

// setOutputProfile records the terminal's colour depth and rebuilds the theme
// when it changes. It reports whether anything changed.
func setOutputProfile(profile colorprofile.Profile) bool {
	if profile == outputProfile {
		return false
	}
	outputProfile = profile
	applyTheme(current)
	return true
}

// colourProfileCame handles Bubble Tea's report of the output's colour depth.
func (m *Model) colourProfileCame(msg tea.ColorProfileMsg) {
	if setOutputProfile(msg.Profile) {
		m.lastFrame = ""
	}
}

// palette256 is the xterm colour at a 256-colour index from 16 up: the 6x6x6
// cube, then the 24-step grey ramp.
func palette256(i int) string {
	if i >= 232 {
		v := 8 + 10*(i-232)
		return fmt.Sprintf("#%02x%02x%02x", v, v, v)
	}
	i -= 16
	levels := [6]int{0, 95, 135, 175, 215, 255}
	return fmt.Sprintf("#%02x%02x%02x", levels[i/36], levels[i/6%6], levels[i%6])
}

// perceivedDistance is the "redmean" approximation of how far apart two
// colours look, which weighs green over red over blue as the eye does. Bubble
// Tea's own rounding treats the channels alike, which is how a dark grey with
// a hint of blue lands on navy.
func perceivedDistance(a, b string) float64 {
	ar, ag, ab := hexRGB(a)
	br, bg, bb := hexRGB(b)
	mean := float64(ar+br) / 2
	dr, dg, db := float64(ar-br), float64(ag-bg), float64(ab-bb)
	return math.Sqrt((2+mean/256)*dr*dr + 4*dg*dg + (2+(255-mean)/256)*db*db)
}

// nearest256 is the palette index from 16 up that looks closest to hex.
func nearest256(hex string) int {
	best, bestD := 16, math.MaxFloat64
	for i := 16; i < 256; i++ {
		if d := perceivedDistance(hex, palette256(i)); d < bestD {
			best, bestD = i, d
		}
	}
	return best
}

// greyStep is the grey ramp entry one step from index i, away from the
// backdrop: lighter over a dark one, darker over a light one.
func greyStep(i int, light bool) int {
	grey := i
	if grey < 232 {
		// Start from the ramp entry the cube colour sits nearest.
		grey = 232 + max(0, min(23, int(math.Round((float64(luma(palette256(i)))-8)/10))))
	}
	if light {
		return max(232, grey-1)
	}
	return min(255, grey+1)
}

func luma(hex string) int {
	r, g, b := hexRGB(hex)
	return int(0.2126*float64(r) + 0.7152*float64(g) + 0.0722*float64(b))
}

// lowColourTones snaps the frame's stacked tones -- the backdrop, the section
// block, the rail and the selection -- to the palette, each by perceived
// distance, and steps any that would land on the one beneath it. It returns
// the hexes the tones should be drawn with, in that order.
func lowColourTones(backdrop, block, panel, selection string) [4]string {
	light := lightHex(backdrop)
	idx := [4]int{nearest256(backdrop), nearest256(block), nearest256(panel), nearest256(selection)}
	for i := 1; i < len(idx); i++ {
		for j := 0; j < i; j++ {
			if idx[i] == idx[j] {
				idx[i] = greyStep(idx[i-1], light)
				j = -1 // check the stepped tone against every one beneath it
				if idx[i] == idx[i-1] {
					break // the ramp ran out; nothing further to step to
				}
			}
		}
	}
	var out [4]string
	for i, v := range idx {
		out[i] = palette256(v)
	}
	return out
}

// snapLowColourTones replaces the theme's derived tones with palette ones when
// the terminal is below truecolor. It runs inside applyTheme, after the tone
// cache is cleared, so panelHex, blockHex and the selection read these. OLED
// paints its rail with the backdrop itself and has nothing to keep apart.
func snapLowColourTones(t *Theme) {
	if !lowColour() || current.Name == "oled" {
		return
	}
	base := backdropBase()
	tones := lowColourTones(base, mix(base, t.Surface, 0.35), mix(base, t.Surface, 0.55), t.Surface)
	toneCache["block"], toneCache["panel"], t.Surface = tones[1], tones[2], tones[3]
}

// phoneContrast lifts the theme's quiet inks on a phone frame. A phone is read
// outdoors and at arm's length, and the idle glyph, the subtle text and the
// state colours sit under 3:1 on the backdrop in most light themes. Text inks
// are lifted to 4.5:1 and state colours to 3:1, by mixing toward the theme's
// own text colour, so each keeps its hue.
var phoneContrast bool

// setPhoneContrast turns the phone inks on or off, rebuilding the theme when
// that changes. It reports whether anything changed.
func setPhoneContrast(on bool) bool {
	if on == phoneContrast {
		return false
	}
	phoneContrast = on
	applyTheme(current)
	return true
}

// syncPhoneContrast follows the frame: the phone inks while the board draws
// the phone's keys.
//
// The tree rows carry colours picked when they were built (a "… N more" row
// keeps the idle ink), so rebuildRows syncs too, before it builds them: rows
// are always built under the inks of the frame they are built for.
func (m *Model) syncPhoneContrast() {
	if setPhoneContrast(m.width > 0 && m.phoneKeys()) {
		m.lastFrame = ""
	}
}

const (
	phoneTextContrast  = 4.5
	phoneStateContrast = 3.0
)

func liftPhoneContrast(t *Theme) {
	if !phoneContrast {
		return
	}
	base := backdropBase()
	for _, ink := range []*string{&t.Subtle, &t.Idle} {
		*ink = liftToward(*ink, t.Text, base, phoneTextContrast)
	}
	for _, ink := range []*string{&t.Working, &t.Waiting, &t.Finished, &t.Errored} {
		*ink = liftToward(*ink, t.Text, base, phoneStateContrast)
	}
}

// liftToward mixes ink toward text in tenths until it reaches the contrast
// ratio against bg, or is text itself.
func liftToward(ink, text, bg string, ratio float64) string {
	for step := 0; step <= 10; step++ {
		out := mix(ink, text, float64(step)/10)
		if contrastRatio(out, bg) >= ratio {
			return out
		}
	}
	return text
}

// contrastRatio is the WCAG contrast ratio of two colours.
func contrastRatio(a, b string) float64 {
	la, lb := relativeLuminance(a), relativeLuminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

func relativeLuminance(hex string) float64 {
	r, g, b := hexRGB(hex)
	channel := func(v int) float64 {
		c := float64(v) / 255
		if c <= 0.03928 {
			return c / 12.92
		}
		return math.Pow((c+0.055)/1.055, 2.4)
	}
	return 0.2126*channel(r) + 0.7152*channel(g) + 0.0722*channel(b)
}
