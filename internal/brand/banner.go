package brand

import (
	"strings"
	"unicode/utf8"
)

// BannerOptions control how the terminal banner is drawn.
type BannerOptions struct {
	Color     bool   // emit ANSI colors (false for --plain / NO_COLOR)
	TrueColor bool   // 24-bit colors; false = nearest 256-color fallback
	Unicode   bool   // use half-block characters; false = ASCII fallback
	Subtitle  string // muted text under the wordmark (tagline or version)
}

// Banner renders LogoPicture for a terminal. Terminal cells are about twice
// as tall as wide, so each character shows two pixels stacked: "▀" with the
// top pixel as foreground and the bottom one as background. The 13-pixel
// logo becomes 7 lines and 79 columns.
//
// Without color, only the outline shapes are drawn (frame, TW, wordmark);
// the screen, buttons and shadow are left blank so TW stays readable.
func Banner(o BannerOptions) string {
	p := LogoPicture()
	at := func(x, y int) Paint {
		if y >= p.H {
			return Paint{}
		}
		return p.Px[y][x]
	}
	var b strings.Builder
	for y := 0; y < p.H; y += 2 {
		var line lineWriter
		line.put(glyph{ch: " "}) // left margin
		for x := range p.W {
			line.put(o.cell(at(x, y), at(x, y+1)))
		}
		if y+2 >= p.H && o.Subtitle != "" {
			// The last line only holds the window's bottom edge, so the
			// subtitle fits there.
			line.trimSpaces()
			// Center it under the wordmark (1 is the left margin).
			x := 1 + wordX + (wordW()-utf8.RuneCountInString(o.Subtitle))/2
			line.put(glyph{ch: strings.Repeat(" ", max(1, x-line.cols))})
			line.put(glyph{ch: o.Subtitle, fg: o.fg(Paint{Role: RoleMuted})})
		}
		line.end()
		line.trimSpaces()
		b.WriteString(line.String())
		b.WriteByte('\n')
	}
	return b.String()
}

// glyph is what one terminal cell shows: text plus its color escapes ("" means
// the terminal's default color).
type glyph struct{ ch, fg, bg string }

// lineWriter builds one banner line. It only writes an escape sequence when
// the color changes, so a row of same-colored blocks costs one escape.
type lineWriter struct {
	strings.Builder
	fg, bg string
	cols   int // visible width
}

func (w *lineWriter) put(g glyph) {
	if g.fg != w.fg || g.bg != w.bg {
		w.end()
		_, _ = w.WriteString(g.fg + g.bg)
		w.fg, w.bg = g.fg, g.bg
	}
	_, _ = w.WriteString(g.ch)
	w.cols += utf8.RuneCountInString(g.ch)
}

// end resets colors if any are active.
func (w *lineWriter) end() {
	if w.fg != "" || w.bg != "" {
		_, _ = w.WriteString(reset)
		w.fg, w.bg = "", ""
	}
}

// trimSpaces drops trailing blank cells. They are always uncolored (put
// resets before them), so trimming never cuts an escape sequence.
func (w *lineWriter) trimSpaces() {
	s := w.String()
	t := strings.TrimRight(s, " ")
	w.cols -= len(s) - len(t)
	w.Reset()
	_, _ = w.WriteString(t)
}

const reset = "\x1b[0m"

// ink reports whether a pixel is drawn when the banner has no colors.
func ink(p Paint) bool {
	switch p.Role {
	case RoleFrame, RoleMark, RoleText, RoleAccent:
		return true
	}
	return false
}

// cell returns the glyph for one terminal cell: top pixel over bottom.
func (o BannerOptions) cell(top, bot Paint) glyph {
	if !o.Color || !o.Unicode {
		t, b := ink(top), ink(bot)
		full, upper, lower := "█", "▀", "▄"
		if !o.Unicode {
			full, upper, lower = "#", `"`, "."
		}
		if !t {
			top = bot // color the glyph by whichever half is drawn
		}
		switch {
		case t && b:
			return glyph{ch: full, fg: o.fg(top)}
		case t:
			return glyph{ch: upper, fg: o.fg(top)}
		case b:
			return glyph{ch: lower, fg: o.fg(top)}
		}
		return glyph{ch: " "}
	}

	switch {
	case top.Role == RoleNone && bot.Role == RoleNone:
		return glyph{ch: " "}
	case bot.Role == RoleNone:
		return glyph{ch: "▀", fg: o.fg(top)}
	case top.Role == RoleNone:
		return glyph{ch: "▄", fg: o.fg(bot)}
	case o.fg(top) == o.fg(bot):
		return glyph{ch: "█", fg: o.fg(top)}
	case bot.Role == RoleText:
		// The terminal's default foreground can't be used as a background
		// color, so draw the lower half instead.
		return glyph{ch: "▄", fg: o.fg(bot), bg: o.bg(top)}
	}
	return glyph{ch: "▀", fg: o.fg(top), bg: o.bg(bot)}
}

// fg is the escape that sets a pixel's color as the foreground. "Tool" uses
// the terminal's own text color, so it reads well on light and dark themes.
func (o BannerOptions) fg(p Paint) string {
	if !o.Color || p.Role == RoleText {
		return ""
	}
	return p.Color(Terminal).ANSI(o.TrueColor)
}

func (o BannerOptions) bg(p Paint) string { return p.Color(Terminal).ANSIBg(o.TrueColor) }

// UTF8Locale reports whether the user's locale can display Unicode, using the
// same precedence as libc: LC_ALL, then LC_CTYPE, then LANG.
func UTF8Locale(getenv func(string) string) bool {
	for _, k := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		if v := getenv(k); v != "" {
			v = strings.ToLower(v)
			return strings.Contains(v, "utf-8") || strings.Contains(v, "utf8")
		}
	}
	return false // POSIX "C" locale
}

// TrueColorTerm reports whether the terminal advertises 24-bit color support
// (the COLORTERM convention used by GNOME Terminal, Konsole, iTerm2, kitty...).
func TrueColorTerm(getenv func(string) string) bool {
	v := strings.ToLower(getenv("COLORTERM"))
	return v == "truecolor" || v == "24bit"
}
