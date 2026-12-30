package ui

import (
	"fmt"
	"image/color"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
)

// index256 is the palette entry Bubble Tea's writer sends for hex on a
// 256-colour terminal.
func index256(t *testing.T, hex string) color.Color {
	t.Helper()
	return colorprofile.ANSI256.Convert(lipgloss.Color(hex))
}

// On a 256-colour terminal, which is what a phone over SSH usually is, every
// theme keeps its selected row, its rail and its backdrop apart, and no tone
// rounds to the navy #00005f a near-grey once did.
func TestEveryThemeKeepsItsTonesApartIn256Colours(t *testing.T) {
	before, theme := outputProfile, current
	t.Cleanup(func() { outputProfile = before; applyTheme(theme) })
	outputProfile = colorprofile.ANSI256
	for _, th := range themes {
		if th.Name == "oled" {
			continue
		}
		applyTheme(th)
		backdrop := index256(t, backdropBase())
		panel := index256(t, panelHex())
		r, g, b, _ := colorSelBg.RGBA()
		sel := index256(t, fmt.Sprintf("#%02x%02x%02x", r>>8, g>>8, b>>8))
		if panel == backdrop {
			t.Errorf("%s: the rail rounds to the backdrop", th.Name)
		}
		if sel == panel {
			t.Errorf("%s: the selected row rounds to the rail", th.Name)
		}
		if sel == backdrop {
			t.Errorf("%s: the selected row rounds to the backdrop", th.Name)
		}
		if panel == index256(t, "#00005f") || sel == index256(t, "#00005f") {
			t.Errorf("%s: a tone rounds to navy", th.Name)
		}
	}
}

// On a phone frame the quiet inks reach their contrast in every theme.
func TestPhoneInksReachTheirContrast(t *testing.T) {
	theme := current
	t.Cleanup(func() { phoneContrast = false; applyTheme(theme) })
	phoneContrast = true
	for _, th := range themes {
		applyTheme(th)
		lifted := th
		liftPhoneContrast(&lifted)
		base := backdropBase()
		if got := contrastRatio(lifted.Subtle, base); got < phoneTextContrast-0.01 && lifted.Subtle != th.Text {
			t.Errorf("%s: subtle text is %.1f:1", th.Name, got)
		}
		for name, ink := range map[string]string{"working": lifted.Working, "waiting": lifted.Waiting, "errored": lifted.Errored} {
			if got := contrastRatio(ink, base); got < phoneStateContrast-0.01 && ink != th.Text {
				t.Errorf("%s: %s is %.1f:1", th.Name, name, got)
			}
		}
	}
}

// A desk frame keeps the theme's inks exactly as written.
func TestTheDeskKeepsItsInks(t *testing.T) {
	m := buildModel(t)
	m.width, m.height = 200, 50
	m.frame()
	if phoneContrast {
		t.Fatal("a desk frame turned the phone inks on")
	}
	m.width, m.height = 48, 25
	m.frame()
	if !phoneContrast {
		t.Error("a phone frame left the phone inks off")
	}
	m.width, m.height = 200, 50
	m.frame()
}

// A phone frame draws no half-block bleeds, quadrant corners or eighth-block
// edges at any size. Those depend on the font filling the cell, which a phone
// terminal's line spacing breaks, and a device named as a phone gets the
// phone frame in landscape too.
func TestThePhoneFrameDrawsNoFragileGlyphs(t *testing.T) {
	for _, size := range [][2]int{{48, 25}, {48, 45}, {40, 30}, {60, 30}, {100, 20}} {
		m := fleetModel(t, 30, size[0], size[1])
		m.themeDevice = "device:phone"
		for _, mode := range []mode{modeList, modeFocus} {
			m.mode = mode
			if frame := ansi.Strip(m.frame()); strings.ContainsAny(frame, "▛▀▄▙▌█▜▟▁▔▏▕") {
				t.Errorf("%dx%d mode %v: the phone frame draws a fragile glyph:\n%s", size[0], size[1], mode, frame)
			}
		}
	}
}
