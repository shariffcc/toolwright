package brand

import (
	"fmt"
	"strings"
)

// SVGStyle selects how theme-dependent colors are written.
type SVGStyle int

// SVG styles.
const (
	// SVGAuto follows the viewer's light/dark preference with a CSS media
	// query (good default for READMEs and browsers).
	SVGAuto  SVGStyle = iota
	SVGDark           // fixed colors for dark backgrounds
	SVGLight          // fixed colors for light backgrounds
)

// SVG renders a scene. The background is transparent unless opaque is set
// (then the theme background is used; SVGAuto uses the light background).
func SVG(s Scene, style SVGStyle, opaque bool) []byte {
	theme := Light
	if style == SVGDark {
		theme = Dark
	}
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" width="%d" height="%d" shape-rendering="crispEdges" role="img" aria-label="Toolwright">`+"\n",
		s.W, s.H, s.W, s.H)
	b.WriteString("<title>Toolwright</title>\n")
	if style == SVGAuto {
		fmt.Fprintf(&b, "<style>.s{fill:%s}.t{fill:%s}.m{fill:%s}.bg{fill:%s}"+
			"@media (prefers-color-scheme:dark){.s{fill:%s}.t{fill:%s}.m{fill:%s}.bg{fill:%s}}</style>\n",
			Light.Shadow.Hex(), Light.Text.Hex(), Light.Muted.Hex(), Light.Background.Hex(),
			Dark.Shadow.Hex(), Dark.Text.Hex(), Dark.Muted.Hex(), Dark.Background.Hex())
	}
	if opaque {
		fmt.Fprintf(&b, `<rect width="%d" height="%d" %s/>`+"\n", s.W, s.H, fill(style, "bg", theme.Background))
	}
	for _, r := range s.Rects {
		var attr string
		switch r.Role {
		case RoleBlock:
			attr = fmt.Sprintf(`fill="%s"`, theme.Rows[r.Row].Hex()) // gradient is theme-independent
		case RoleShadow:
			attr = fill(style, "s", theme.Shadow)
		case RoleText:
			attr = fill(style, "t", theme.Text)
		case RoleMuted:
			attr = fill(style, "m", theme.Muted)
		}
		fmt.Fprintf(&b, `<rect x="%d" y="%d" width="%d" height="%d" %s/>`+"\n", r.X, r.Y, r.W, r.H, attr)
	}
	b.WriteString("</svg>\n")
	return []byte(b.String())
}

// fill returns a class attribute in auto mode, else a fixed fill color.
func fill(style SVGStyle, class string, c Color) string {
	if style == SVGAuto {
		return fmt.Sprintf(`class="%s"`, class)
	}
	return fmt.Sprintf(`fill="%s"`, c.Hex())
}
