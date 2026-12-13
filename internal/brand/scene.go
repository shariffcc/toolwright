package brand

// Rect is an axis-aligned rectangle in scene units.
type Rect struct {
	X, Y, W, H int
	Paint
}

// Scene is a list of rectangles on a W×H canvas. SVGs and PNGs are both
// rendered from scenes, which is what keeps every asset identical.
type Scene struct {
	W, H  int
	Rects []Rect
}

// addPicture draws p at (x, y) with each pixel unit×unit. Horizontal runs of
// equal pixels are merged into one rectangle, which keeps SVGs small and
// avoids hairline seams between pixels.
func (s *Scene) addPicture(p Picture, x, y, unit int) {
	for r, row := range p.Px {
		for c := 0; c < len(row); {
			px := row[c]
			end := c + 1
			for end < len(row) && row[end] == px {
				end++
			}
			if px.Role != RoleNone {
				s.Rects = append(s.Rects, Rect{X: x + c*unit, Y: y + r*unit, W: (end - c) * unit, H: unit, Paint: px})
			}
			c = end
		}
	}
}

// addText draws text in the small pixel font at (x, y), each pixel unit×unit.
func (s *Scene) addText(text string, x, y, unit int, paint Paint) {
	rows := TextGrid(text)
	p := newPicture(len(rows[0]), len(rows))
	p.grid(rows, 0, 0, func(int, int) Paint { return paint })
	s.addPicture(p, x, y, unit)
}

// MarkPicture is the TW mark with its shadow and no window. The window does
// not fit a 16px favicon, so that one size uses the bare mark.
func MarkPicture() Picture {
	p := newPicture(len(Mark[0])+1, len(Mark)+1) // +1: the shadow
	p.grid(Mark, 1, 1, func(int, int) Paint { return Paint{Role: RoleShadow} })
	p.grid(Mark, 0, 0, func(_, r int) Paint { return Paint{Role: RoleMark, Row: r} })
	return p
}

// centered places p in the middle of a grid×grid canvas.
func centered(p Picture, grid int) Scene {
	s := Scene{W: grid, H: grid}
	s.addPicture(p, (grid-p.W)/2, (grid-p.H)/2, 1)
	return s
}

// IconScene is the window centered on a grid×grid canvas. One scene unit is
// one pixel when rasterized at grid px, so small sizes stay pixel-perfect.
func IconScene(grid int) Scene { return centered(IconPicture(), grid) }

// MarkScene is the bare mark centered on a grid×grid canvas (16px favicon).
func MarkScene(grid int) Scene { return centered(MarkPicture(), grid) }

// LogoScene is the full logo with a small margin.
func LogoScene() Scene {
	const unit, pad = 6, 6
	p := LogoPicture()
	s := Scene{W: pad + p.W*unit + pad, H: pad + p.H*unit + pad}
	s.addPicture(p, pad, pad, unit)
	return s
}

// SocialScene is the 1280×640 GitHub social preview: the logo with the
// tagline centered under the wordmark, then a divider and a footer with the
// repo link on the left and the author's site on the right. One unit is one
// output pixel.
func SocialScene() Scene {
	const w, h = 1280, 640
	const unit, gap = 14, 40
	const footTop, iconUnit, footUnit = 530, 2, 3
	p := LogoPicture()
	logoW, logoH := p.W*unit, p.H*unit
	// The tagline uses the biggest pixel size (up to 4) that still fits
	// under the wordmark.
	tagUnit := 4
	for tagUnit > 1 && textWidth(Tagline)*tagUnit > wordW()*unit {
		tagUnit--
	}
	tagH := glyphH * tagUnit

	// The logo and tagline are centered in the space above the footer.
	x, y := (w-logoW)/2, (footTop-logoH-gap-tagH)/2
	s := Scene{W: w, H: h}
	s.addPicture(p, x, y, unit)
	tagX := x + wordX*unit + (wordW()*unit-textWidth(Tagline)*tagUnit)/2
	s.addText(Tagline, tagX, y+logoH+gap, tagUnit, Paint{Role: RoleMuted})

	// Footer: a divider as wide as the logo, then the two links, each with
	// its icon, aligned to the logo's left and right edges.
	left, right := x, x+logoW
	s.Rects = append(s.Rects, Rect{X: left, Y: footTop, W: logoW, H: 2, Paint: Paint{Role: RoleLine}})
	iconSize := len(githubIcon) * iconUnit
	iconY := footTop + 28
	// Center the letters' cap height (7 font rows) on the icon.
	textY := iconY + (iconSize-7*footUnit)/2
	const iconGap = 14

	s.addIcon(githubIcon, left, iconY, iconUnit, githubIconPaints)
	s.addText(RepoURL, left+iconSize+iconGap, textY, footUnit, Paint{Role: RoleText})

	siteX := right - textWidth(Website)*footUnit
	s.addIcon(siteIcon, siteX-iconGap-iconSize, iconY, iconUnit, siteIconPaints)
	s.addText(Website, siteX, textY, footUnit, Paint{Role: RoleText})
	return s
}

// addIcon draws a small grid icon; paints maps each character to a pixel and
// anything else (like '.') is left empty.
func (s *Scene) addIcon(rows []string, x, y, unit int, paints map[rune]Paint) {
	p := newPicture(len(rows[0]), len(rows))
	for r, line := range rows {
		for c, ch := range line {
			p.Px[r][c] = paints[ch] // missing keys give the zero Paint: empty
		}
	}
	s.addPicture(p, x, y, unit)
}

// textWidth is the width of s in the small pixel font, in font pixels.
func textWidth(s string) int { return len([]rune(s))*(glyphW+1) - 1 }
