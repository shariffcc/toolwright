// Package output renders command results as a styled table, plain text, or
// the JSON envelope. Data goes to stdout; human messages go to stderr.
package output

// Mode selects how results are rendered.
type Mode int

// The three output modes. iota is Go's auto-incrementing constant counter.
const (
	ModeStyled Mode = iota // colors + box drawing (interactive terminal)
	ModePlain              // no colors, no boxes: safe for pipes and grep
	ModeJSON               // the JSON envelope only
)

func (m Mode) String() string {
	switch m {
	case ModeStyled:
		return "styled"
	case ModePlain:
		return "plain"
	case ModeJSON:
		return "json"
	default:
		return "unknown"
	}
}

// DetectOptions are the inputs that decide the output mode.
type DetectOptions struct {
	JSON      bool   // --json
	Plain     bool   // --plain
	NoColor   bool   // NO_COLOR env var is set (any value, per no-color.org)
	Color     string // config general.color: auto | always | never
	StdoutTTY bool   // stdout is an interactive terminal
}

// DetectMode applies the precedence: --json > --plain > NO_COLOR > config > TTY.
func DetectMode(o DetectOptions) Mode {
	switch {
	case o.JSON:
		return ModeJSON
	case o.Plain, o.NoColor:
		return ModePlain
	case o.Color == "always":
		return ModeStyled
	case o.Color == "never":
		return ModePlain
	case o.StdoutTTY:
		return ModeStyled
	default:
		return ModePlain
	}
}
