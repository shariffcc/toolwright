package brand

// Role says which theme color a rectangle uses.
type Role int

// Rectangle roles.
const (
	RoleBlock  Role = iota // gradient color of Rect.Row
	RoleShadow             // drop shadow
	RoleText               // wordmark
	RoleMuted              // tagline
)

// Rect is an axis-aligned rectangle in scene units.
type Rect struct {
	X, Y, W, H int
	Role       Role
	Row        int // gradient row, for RoleBlock
}

// Scene is a list of rectangles on a W×H canvas. SVGs and PNGs are both
// rendered from scenes, which is what keeps every asset identical.
type Scene struct {
	W, H  int
	Rects []Rect
}

// addMark draws the mark (with shadow) at (x, y) with each cell unit×unit.
// Horizontal runs of equal cells are merged into one rectangle, which keeps
// SVGs small and avoids hairline seams between cells.
func (s *Scene) addMark(x, y, unit int) {
	for r, row := range MarkCells(true) {
		for c := 0; c < len(row); {
			cell := row[c]
			end := c + 1
			for end < len(row) && row[end] == cell {
				end++
			}
			switch cell.Kind {
			case Block:
				s.Rects = append(s.Rects, Rect{X: x + c*unit, Y: y + r*unit, W: (end - c) * unit, H: unit, Role: RoleBlock, Row: cell.Row})
			case Shadow:
				s.Rects = append(s.Rects, Rect{X: x + c*unit, Y: y + r*unit, W: (end - c) * unit, H: unit, Role: RoleShadow})
			}
			c = end
		}
	}
}

// addText draws s in the pixel font at (x, y) with each pixel unit×unit.
func (s *Scene) addText(text string, x, y, unit int, role Role) {
	for r, row := range TextGrid(text) {
		for c := 0; c < len(row); {
			if row[c] != '#' {
				c++
				continue
			}
			end := c + 1
			for end < len(row) && row[end] == '#' {
				end++
			}
			s.Rects = append(s.Rects, Rect{X: x + c*unit, Y: y + r*unit, W: (end - c) * unit, H: unit, Role: role})
			c = end
		}
	}
}

func markSize() (w, h int) { return len(Mark[0]) + 1, len(Mark) + 1 } // +1: shadow

func textWidth(s string) int { return len([]rune(s))*(glyphW+1) - 1 }

// IconScene is the mark alone, centered on a grid×grid canvas. With grid 16,
// one scene unit is one pixel of the 16px favicon, so small sizes stay
// pixel-perfect; larger icons use a bigger grid to get a margin.
func IconScene(grid int) Scene {
	mw, mh := markSize()
	s := Scene{W: grid, H: grid}
	s.addMark((grid-mw+1)/2, (grid-mh)/2, 1)
	return s
}

// LogoScene is the mark with the "toolwright" wordmark to its right.
func LogoScene() Scene {
	const unit, textUnit, pad, gap = 6, 2, 6, 18
	mw, mh := markSize()
	markW, markH := mw*unit, mh*unit
	textW, textH := textWidth(Name)*textUnit, glyphH*textUnit

	s := Scene{W: pad + markW + gap + textW + pad, H: pad + markH + pad}
	s.addMark(pad, pad, unit)
	// Center the wordmark on the letters (not counting the shadow row).
	s.addText(Name, pad+markW+gap, pad+(len(Mark)*unit-textH)/2+textUnit, textUnit, RoleText)
	return s
}

// SocialScene is the 1280×640 GitHub social preview: mark, wordmark and
// tagline stacked and centered. One unit is one output pixel.
func SocialScene() Scene {
	const w, h = 1280, 640
	const unit, nameUnit, tagUnit = 32, 8, 4
	const gap1, gap2 = 48, 28
	mw, mh := markSize()
	markW, markH := mw*unit, mh*unit
	nameW, nameH := textWidth(Name)*nameUnit, glyphH*nameUnit
	tagW, tagH := textWidth(Tagline)*tagUnit, glyphH*tagUnit

	total := markH + gap1 + nameH + gap2 + tagH
	y := (h - total) / 2
	s := Scene{W: w, H: h}
	s.addMark((w-markW)/2+unit/2, y, unit) // +unit/2: the shadow column shouldn't pull it left
	y += markH + gap1
	s.addText(Name, (w-nameW)/2, y, nameUnit, RoleText)
	y += nameH + gap2
	s.addText(Tagline, (w-tagW)/2, y, tagUnit, RoleMuted)
	return s
}
