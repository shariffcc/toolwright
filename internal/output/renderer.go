package output

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"charm.land/lipgloss/v2"
	"charm.land/lipgloss/v2/table"
)

// Level classifies a status value so it can be colored consistently.
type Level int

// Status levels, from neutral to bad.
const (
	LevelNone Level = iota
	LevelOK
	LevelWarn
	LevelBad
	LevelDim
)

// Options configure a Renderer.
type Options struct {
	Mode      Mode
	Stdout    io.Writer // data
	Stderr    io.Writer // human messages: warnings, notes, spinners
	Quiet     bool      // suppress notes/warnings on stderr (errors still print)
	StderrTTY bool      // spinners are only drawn on an interactive stderr
}

// Renderer writes human-readable output. Commands never print directly; they
// describe *what* to show (a table, key/value pairs) and the Renderer decides
// *how* based on the mode. That keeps colors/boxes consistent everywhere.
type Renderer struct {
	opts   Options
	styles styles
}

type styles struct {
	header, title, key, ok, warn, bad, dim, border lipgloss.Style
}

// New creates a Renderer.
func New(opts Options) *Renderer {
	// Basic ANSI colors (0-15) render correctly on every terminal, so no
	// color-profile downsampling is needed.
	return &Renderer{opts: opts, styles: styles{
		header: lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("6")),
		title:  lipgloss.NewStyle().Bold(true),
		key:    lipgloss.NewStyle().Foreground(lipgloss.Color("6")),
		ok:     lipgloss.NewStyle().Foreground(lipgloss.Color("2")),
		warn:   lipgloss.NewStyle().Foreground(lipgloss.Color("3")),
		bad:    lipgloss.NewStyle().Foreground(lipgloss.Color("1")).Bold(true),
		dim:    lipgloss.NewStyle().Foreground(lipgloss.Color("8")),
		border: lipgloss.NewStyle().Foreground(lipgloss.Color("8")),
	}}
}

// Mode reports the active output mode.
func (r *Renderer) Mode() Mode { return r.opts.Mode }

// Stdout returns the data writer (for commands that stream raw output).
func (r *Renderer) Stdout() io.Writer { return r.opts.Stdout }

func (r *Renderer) styled() bool { return r.opts.Mode == ModeStyled }

// Status colors text according to its level. In plain mode it is unchanged.
// Use it for table cells such as "OK", "92%" or "expired".
func (r *Renderer) Status(level Level, text string) string {
	if !r.styled() {
		return text
	}
	switch level {
	case LevelOK:
		return r.styles.ok.Render(text)
	case LevelWarn:
		return r.styles.warn.Render(text)
	case LevelBad:
		return r.styles.bad.Render(text)
	case LevelDim:
		return r.styles.dim.Render(text)
	default:
		return text
	}
}

// Title prints a section title to stdout.
func (r *Renderer) Title(text string) {
	if r.styled() {
		text = r.styles.title.Render(text)
	}
	fmt.Fprintln(r.opts.Stdout, text)
}

// Line prints one line of data to stdout.
func (r *Renderer) Line(format string, args ...any) {
	fmt.Fprintf(r.opts.Stdout, format+"\n", args...)
}

// Blank prints an empty line to stdout (section separator).
func (r *Renderer) Blank() { fmt.Fprintln(r.opts.Stdout) }

// Table is a simple header + rows table.
type Table struct {
	Headers []string
	Rows    [][]string
}

// Table prints t to stdout: a rounded box in styled mode, aligned columns in
// plain mode.
func (r *Renderer) Table(t Table) {
	if len(t.Rows) == 0 {
		return
	}
	if !r.styled() {
		r.plainTable(t)
		return
	}
	tbl := table.New().
		Border(lipgloss.RoundedBorder()).
		BorderStyle(r.styles.border).
		Headers(t.Headers...).
		Rows(t.Rows...).
		StyleFunc(func(row, _ int) lipgloss.Style {
			s := lipgloss.NewStyle().Padding(0, 1)
			if row == table.HeaderRow {
				return s.Inherit(r.styles.header)
			}
			return s
		})
	fmt.Fprintln(r.opts.Stdout, tbl.String())
}

// plainTable aligns columns with tabwriter, which pads cells so columns line
// up. Headers are upper-cased, like `ps` and `docker ps` do.
func (r *Renderer) plainTable(t Table) {
	tw := tabwriter.NewWriter(r.opts.Stdout, 0, 0, 2, ' ', 0)
	if len(t.Headers) > 0 {
		hs := make([]string, len(t.Headers))
		for i, h := range t.Headers {
			hs[i] = strings.ToUpper(h)
		}
		fmt.Fprintln(tw, strings.Join(hs, "\t"))
	}
	for _, row := range t.Rows {
		fmt.Fprintln(tw, strings.Join(row, "\t"))
	}
	_ = tw.Flush() // writing to stdout; nothing useful to do on failure
}

// KV is one key/value line.
type KV struct {
	Key   string
	Value string
}

// KVs prints aligned "key: value" lines to stdout.
func (r *Renderer) KVs(pairs []KV) {
	width := 0
	for _, p := range pairs {
		width = max(width, len(p.Key))
	}
	for _, p := range pairs {
		key := fmt.Sprintf("%-*s", width+1, p.Key+":")
		if r.styled() {
			key = r.styles.key.Render(key)
		}
		fmt.Fprintf(r.opts.Stdout, "  %s %s\n", key, p.Value)
	}
}

// Warn prints a warning to stderr.
func (r *Renderer) Warn(format string, args ...any) {
	r.message(r.styles.warn, "!", format, args...)
}

// Note prints an informational message to stderr.
func (r *Renderer) Note(format string, args ...any) {
	r.message(r.styles.dim, "·", format, args...)
}

// Success prints a success message to stderr.
func (r *Renderer) Success(format string, args ...any) {
	r.message(r.styles.ok, "✓", format, args...)
}

// Error prints an error to stderr. It is never suppressed by --quiet.
func (r *Renderer) Error(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	prefix := "tw: "
	if r.styled() {
		prefix = r.styles.bad.Render("tw:") + " "
	}
	fmt.Fprintln(r.opts.Stderr, prefix+msg)
}

func (r *Renderer) message(style lipgloss.Style, symbol, format string, args ...any) {
	if r.opts.Quiet || r.opts.Mode == ModeJSON {
		return
	}
	msg := fmt.Sprintf(format, args...)
	if r.styled() {
		symbol = style.Render(symbol)
	}
	fmt.Fprintf(r.opts.Stderr, "%s %s\n", symbol, msg)
}
