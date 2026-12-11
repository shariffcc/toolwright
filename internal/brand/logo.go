// Package brand is the single source of truth for Toolwright's logo.
//
// The logo is a grid of square blocks spelling "TW" with a drop shadow. Every
// output (the terminal banner, the SVGs, the PNG/ICO icons and the social
// preview) is generated from Mark and Palette below, so the terminal and the
// web always match. To change the logo, edit this file and run `make brand`.
package brand

import "fmt"

// Mark is the logo grid: '#' is a block, '.' is empty. Each row gets its own
// gradient color (see Theme.Rows), top to bottom.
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

// Theme is the full color pattern for one background.
type Theme struct {
	Name       string
	Rows       []Color // gradient, one color per Mark row
	Shadow     Color
	Text       Color // wordmark
	Muted      Color // tagline
	Background Color
}

// gradient is the one accent hue, Ubuntu-style orange (#E95420 in the
// middle), stepped from a light tint to a deep shade. It is identical in
// every theme: only shadow, text and background adapt.
var gradient = []Color{
	RGBHex("#F9A87B"), RGBHex("#F4834F"), RGBHex("#E95420"),
	RGBHex("#D4461A"), RGBHex("#B83A14"), RGBHex("#952E0F"),
}

// Themes. Terminal is used for the banner; Dark/Light for web assets.
// Dark uses the aubergine of Ubuntu's terminal as its background.
var (
	Terminal = Theme{Name: "terminal", Rows: gradient,
		Shadow: RGBHex("#5E2750"), Text: RGBHex("#FFFFFF"), Muted: RGBHex("#AEA79F")}
	Dark = Theme{Name: "dark", Rows: gradient,
		Shadow: RGBHex("#5E2750"), Text: RGBHex("#FFFFFF"), Muted: RGBHex("#AEA79F"), Background: RGBHex("#300A24")}
	Light = Theme{Name: "light", Rows: gradient,
		Shadow: RGBHex("#D9D4CF"), Text: RGBHex("#2C001E"), Muted: RGBHex("#5C5C5C"), Background: RGBHex("#FFFFFF")}
)

// Tagline is used by the banner and the social preview.
const (
	Name    = "toolwright"
	Tagline = "Crafted tools for your terminal."
)

// CellKind says what to draw in a grid cell.
type CellKind int

// Cell kinds.
const (
	Empty CellKind = iota
	Block
	Shadow
)

// Cell is one square of the rendered mark.
type Cell struct {
	Kind CellKind
	Row  int // Mark row of the block (selects the gradient color)
}

// MarkCells returns the mark as a grid including its drop shadow: a shadow
// cell sits one step down-right of every block, wherever that spot is empty.
// The result is one row and one column larger than Mark.
func MarkCells(withShadow bool) [][]Cell {
	h, w := len(Mark), len(Mark[0])
	if withShadow {
		h, w = h+1, w+1
	}
	isBlock := func(r, c int) bool {
		return r >= 0 && r < len(Mark) && c >= 0 && c < len(Mark[r]) && Mark[r][c] == '#'
	}
	grid := make([][]Cell, h)
	for r := range grid {
		grid[r] = make([]Cell, w)
		for c := range grid[r] {
			switch {
			case isBlock(r, c):
				grid[r][c] = Cell{Kind: Block, Row: r}
			case withShadow && isBlock(r-1, c-1):
				grid[r][c] = Cell{Kind: Shadow}
			}
		}
	}
	return grid
}
