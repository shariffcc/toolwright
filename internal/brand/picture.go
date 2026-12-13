package brand

// Role says what a pixel of the logo is, which decides its color.
type Role int

// Pixel roles. RoleNone is the zero value, so a fresh picture is empty.
const (
	RoleNone   Role = iota
	RoleFrame       // window frame and title bar (orange)
	RoleScreen      // dark terminal screen
	RoleDot         // title-bar buttons
	RoleMark        // TW, gradient color of Paint.Row
	RoleShadow      // TW drop shadow
	RoleText        // "Tool": theme text color
	RoleAccent      // "Wright": orange gradient color of Paint.Row
	RoleMuted       // tagline
	RoleLine        // divider line in the social preview
	RoleIcon        // footer icon, color iconPalette[Paint.Row]

	roleCount // number of roles; keep last
)

// Paint is one pixel: its role plus, for gradients, the row that picks the
// color. It is a comparable struct, so equal neighbours can be merged.
type Paint struct {
	Role Role
	Row  int
}

// Color returns the paint's color in a theme. Only RoleText, RoleMuted and the
// background change between themes.
func (p Paint) Color(t Theme) Color {
	switch p.Role {
	case RoleFrame:
		return frameColor
	case RoleScreen:
		return screenColor
	case RoleDot:
		return dotColor
	case RoleMark:
		return markRows[p.Row]
	case RoleShadow:
		return markShadow
	case RoleText:
		return t.Text
	case RoleAccent:
		return wordRows[min(p.Row, len(wordRows)-1)]
	case RoleMuted:
		return t.Muted
	case RoleLine:
		return lineColor
	case RoleIcon:
		return iconPalette[p.Row]
	}
	return t.Background
}

// Picture is a grid of pixels, indexed Px[y][x].
type Picture struct {
	W, H int
	Px   [][]Paint
}

func newPicture(w, h int) Picture {
	px := make([][]Paint, h)
	for y := range px {
		px[y] = make([]Paint, w)
	}
	return Picture{W: w, H: h, Px: px}
}

func (p Picture) fill(x, y, w, h int, paint Paint) {
	for j := y; j < y+h; j++ {
		for i := x; i < x+w; i++ {
			p.Px[j][i] = paint
		}
	}
}

// grid paints every '#' of rows at (x, y); paint picks the pixel per cell.
func (p Picture) grid(rows []string, x, y int, paint func(col, row int) Paint) {
	for r, line := range rows {
		for c, ch := range line {
			if ch == '#' {
				p.Px[y+r][x+c] = paint(c, r)
			}
		}
	}
}

// Window geometry. The window is a rounded rectangle (corners cut by one
// pixel) with a two-pixel title bar, three buttons on the right, and the TW
// mark on the screen. The wordmark sits wordGap pixels to its right.
const (
	winW, winH = 19, 13
	wordGap    = 3

	// The screen is everything inside the frame below the title bar.
	screenX, screenY = 1, 3
	screenW, screenH = winW - 2, winH - 4

	// markX, markY center the mark plus its one-pixel shadow on the screen.
	markX = screenX + (screenW-(14+1))/2 // 14 = len(Mark[0])
	markY = screenY + (screenH-(6+1))/2  // 6 = len(Mark)
)

// window draws the terminal window with the mark at (x, y).
func (p Picture) window(x, y int) {
	frame := Paint{Role: RoleFrame}
	p.fill(x+1, y, winW-2, winH, frame) // the frame is a filled rounded rect...
	p.fill(x, y+1, winW, winH-2, frame)
	p.fill(x+screenX, y+screenY, screenW, screenH, Paint{Role: RoleScreen}) // ...with the screen cut out below the title bar
	for k := range 3 {
		p.Px[y+1][x+winW-3-2*k] = Paint{Role: RoleDot}
	}
	// The shadow goes first so the mark covers it, leaving a one-pixel
	// offset down and to the right.
	p.grid(Mark, x+markX+1, y+markY+1, func(int, int) Paint { return Paint{Role: RoleShadow} })
	p.grid(Mark, x+markX, y+markY, func(_, r int) Paint { return Paint{Role: RoleMark, Row: r} })
}

// IconPicture is the window alone.
func IconPicture() Picture {
	p := newPicture(winW, winH)
	p.window(0, 0)
	return p
}

// wordX is where the wordmark starts in LogoPicture.
const wordX = winW + wordGap

// wordW is the wordmark's width in pixels.
func wordW() int { return len(WordGrid(Wordmark)[0]) }

// LogoPicture is the full logo: the window, then "ToolWright" with "Tool" in
// the theme's text color and "Wright" in the orange gradient. The capitals
// are centered on the window; the 'g' descender hangs below.
func LogoPicture() Picture {
	word := WordGrid(Wordmark)
	p := newPicture(wordX+wordW(), winH)
	p.window(0, 0)
	toolW := len(WordGrid(Wordmark[:4])[0])
	wordY := (winH - wordCap) / 2
	p.grid(word, wordX, wordY, func(c, r int) Paint {
		if c < toolW {
			return Paint{Role: RoleText}
		}
		return Paint{Role: RoleAccent, Row: r}
	})
	return p
}
