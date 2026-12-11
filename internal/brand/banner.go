package brand

import (
	"strings"
)

// BannerOptions control how the terminal banner is drawn.
type BannerOptions struct {
	Color     bool     // emit ANSI colors (false for --plain / NO_COLOR)
	TrueColor bool     // 24-bit colors; false = nearest 256-color fallback
	Unicode   bool     // use block characters; false = ASCII fallback
	Lines     []string // text shown to the right of the mark, from the 3rd row
}

// Banner renders the mark with optional text to its right. Each grid cell is
// two characters wide so blocks look square in a terminal. The result is at
// most len(Mark)+1 lines and fits in 80 columns for short Lines.
func Banner(o BannerOptions) string {
	block, shade := "██", "░░"
	if !o.Unicode {
		block, shade = "##", ".."
	}
	paint := func(c Color, s string) string {
		if !o.Color {
			return s
		}
		return c.ANSI(o.TrueColor) + s + "\x1b[0m"
	}

	cells := MarkCells(true)
	var b strings.Builder
	for r, row := range cells {
		var line strings.Builder
		line.WriteString("  ")
		for _, cell := range row {
			switch cell.Kind {
			case Block:
				line.WriteString(paint(Terminal.Rows[cell.Row], block))
			case Shadow:
				line.WriteString(paint(Terminal.Shadow, shade))
			default:
				line.WriteString("  ")
			}
		}
		// Text starts on the third row so it sits beside the middle of the mark.
		if i := r - 2; i >= 0 && i < len(o.Lines) {
			text := o.Lines[i]
			if o.Color {
				if i == 0 {
					text = "\x1b[1m" + text + "\x1b[0m" // bold name
				} else {
					text = paint(Terminal.Muted, text)
				}
			}
			line.WriteString("   " + text)
		}
		b.WriteString(strings.TrimRight(line.String(), " "))
		b.WriteByte('\n')
	}
	return b.String()
}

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
