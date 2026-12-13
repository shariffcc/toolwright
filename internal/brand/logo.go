// Package brand is the single source of truth for Toolwright's logo.
//
// The logo is a small terminal window (orange frame, dark screen) with a
// block "TW" inside, followed by a big two-tone "ToolWright" wordmark. It is
// drawn once as a pixel picture (see picture.go); every output (the terminal
// banner, the SVGs, the PNG/ICO icons and the social preview) is generated
// from that picture, so the terminal and the web always match. To change the
// logo, edit this package and run `make brand`.
package brand

import (
	"fmt"
	"math"
)

// Mark is the "TW" grid: '#' is a block, '.' is empty. Each row gets its own
// gradient color (see markRows), top to bottom.
var Mark = []string{
	"######.##...##",
	"######.##...##",
	"..##...##.#.##",
	"..##...##.#.##",
	"..##...#######",
	"..##....##.##.",
}

// Color is an exact 24-bit RGB color. Terminals with true-color support get
// it exactly; older 256-color terminals get Xterm256(), the nearest palette
// entry, which is computed from the same value (no second list to keep in sync).
type Color struct{ R, G, B uint8 }

// RGBHex parses "#rrggbb". It is only used for the palette literals below, so
// a malformed value is a programming error and panics at startup.
func RGBHex(s string) Color {
	var c Color
	if _, err := fmt.Sscanf(s, "#%02x%02x%02x", &c.R, &c.G, &c.B); err != nil || len(s) != 7 {
		panic("brand: bad color " + s)
	}
	return c
}

// Hex returns "#rrggbb".
func (c Color) Hex() string { return fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B) }

// RGB returns the components.
func (c Color) RGB() (r, g, b uint8) { return c.R, c.G, c.B }

// xtermRGB returns the color of xterm-256 palette entry i (16-255): a 6×6×6
// color cube from 16 to 231, then a 24-step gray ramp.
func xtermRGB(i int) Color {
	if i >= 232 {
		v := uint8(8 + 10*(i-232)) //nolint:gosec // at most 238
		return Color{v, v, v}
	}
	levels := [6]uint8{0, 95, 135, 175, 215, 255}
	i -= 16
	return Color{levels[i/36], levels[(i/6)%6], levels[i%6]}
}

// Xterm256 returns the nearest xterm-256 palette index (16-255). Entries 0-15
// are skipped because terminal themes redefine them.
func (c Color) Xterm256() uint8 {
	best, bestDist := 16, -1
	for i := 16; i <= 255; i++ {
		x := xtermRGB(i)
		dr, dg, db := int(c.R)-int(x.R), int(c.G)-int(x.G), int(c.B)-int(x.B)
		if d := dr*dr + dg*dg + db*db; bestDist < 0 || d < bestDist {
			best, bestDist = i, d
		}
	}
	return uint8(best) //nolint:gosec // 16..255
}

// ANSI returns the escape sequence that sets this foreground color.
func (c Color) ANSI(trueColor bool) string {
	if trueColor {
		return fmt.Sprintf("\x1b[38;2;%d;%d;%dm", c.R, c.G, c.B)
	}
	return fmt.Sprintf("\x1b[38;5;%dm", c.Xterm256())
}

// ANSIBg returns the escape sequence that sets this background color.
func (c Color) ANSIBg(trueColor bool) string {
	if trueColor {
		return fmt.Sprintf("\x1b[48;2;%d;%d;%dm", c.R, c.G, c.B)
	}
	return fmt.Sprintf("\x1b[48;5;%dm", c.Xterm256())
}

// ramp returns n colors spread evenly along the stops, so a gradient can be
// stretched over any number of rows without a second hand-made list.
func ramp(stops []Color, n int) []Color {
	lerp := func(a, b uint8, t float64) uint8 {
		return uint8(math.Round(float64(a) + (float64(b)-float64(a))*t))
	}
	out := make([]Color, n)
	for i := range out {
		t := float64(i) / float64(max(1, n-1)) * float64(len(stops)-1)
		k := min(int(t), len(stops)-2)
		f := t - float64(k)
		a, b := stops[k], stops[k+1]
		out[i] = Color{lerp(a.R, b.R, f), lerp(a.G, b.G, f), lerp(a.B, b.B, f)}
	}
	return out
}

// Fixed palette. Everything inside the window sits on its own dark screen,
// so these colors are the same on light and dark backgrounds.
var (
	// gradient is the one accent hue, Ubuntu-style orange (#E95420 in the
	// middle), stepped from a light tint to a deep shade.
	gradient = []Color{
		RGBHex("#F9A87B"), RGBHex("#F4834F"), RGBHex("#E95420"),
		RGBHex("#D4461A"), RGBHex("#B83A14"), RGBHex("#952E0F"),
	}
	frameColor  = RGBHex("#E95420") // window frame and title bar
	screenColor = RGBHex("#2C001E") // the terminal screen
	dotColor    = RGBHex("#FFFFFF") // title-bar buttons
	markShadow  = RGBHex("#77216F") // TW drop shadow
	lineColor   = RGBHex("#5E2750") // divider in the social preview
	// markRows fades TW from white to peach, one color per Mark row.
	markRows = ramp([]Color{RGBHex("#FFFFFF"), RGBHex("#F9A87B")}, len(Mark))
	// wordRows spreads the orange gradient over the wordmark's cap height;
	// descender rows reuse the last color.
	wordRows = ramp(gradient, wordCap)
)

// Theme holds the colors that depend on the background: "Tool" in the
// wordmark, the tagline and the background itself.
type Theme struct {
	Name       string
	Text       Color // "Tool" in the wordmark
	Muted      Color // tagline
	Background Color
}

// Themes. Terminal is used for the banner (where "Tool" uses the terminal's
// own foreground color); Dark/Light are for web assets. Dark uses the
// aubergine of Ubuntu's terminal as its background.
var (
	Terminal = Theme{Name: "terminal", Text: RGBHex("#F7F7F7"), Muted: RGBHex("#AEA79F")}
	Dark     = Theme{Name: "dark", Text: RGBHex("#F7F7F7"), Muted: RGBHex("#AEA79F"), Background: RGBHex("#300A24")}
	Light    = Theme{Name: "light", Text: RGBHex("#2C001E"), Muted: RGBHex("#5C5C5C"), Background: RGBHex("#FFFFFF")}
)

// Brand text. Name is the command and package name; Wordmark is how the
// logo spells it.
const (
	Name     = "toolwright"
	Wordmark = "ToolWright"
	Tagline  = "Everyday Debian tools in one command."
	RepoURL  = "github.com/shariffcc/toolwright"
	Website  = "www.shariff.cc" // the author's site, credited in the social preview
)
