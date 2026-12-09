package cli

import (
	"os"

	"golang.org/x/term"

	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/version"
)

// result is what a command hands back for rendering.
type result struct {
	Data     any                    // becomes envelope.data with --json
	Warnings []string               // envelope.warnings, or "! ..." lines on stderr
	Err      error                  // e.g. a failed check: data is still shown
	Human    func(*output.Renderer) // draws the human view (table, key/values)
}

// emit renders a command result and returns res.Err, so a command can end with
// `return a.emit(result{...})`.
func (a *app) emit(res result) error {
	if a.out.Mode() == output.ModeJSON {
		env := output.NewEnvelope(a.tool, version.Short(), res.Data, res.Warnings, res.Err)
		a.envelopeWritten = true
		if err := output.WriteJSON(a.stdout, env); err != nil {
			return err
		}
		return res.Err
	}
	if res.Human != nil {
		res.Human(a.out)
	}
	for _, w := range res.Warnings {
		a.out.Warn("%s", w)
	}
	return res.Err
}

// newRenderer picks the output mode from flags, environment and terminal.
func (a *app) newRenderer(colorSetting string) *output.Renderer {
	_, noColor := os.LookupEnv("NO_COLOR")
	mode := output.DetectMode(output.DetectOptions{
		JSON:      a.flags.JSON,
		Plain:     a.flags.Plain,
		NoColor:   noColor,
		Color:     colorSetting,
		StdoutTTY: isTerminal(a.stdout),
	})
	return output.New(output.Options{
		Mode:      mode,
		Stdout:    a.stdout,
		Stderr:    a.stderr,
		Quiet:     a.flags.Quiet,
		StderrTTY: isTerminal(a.stderr),
	})
}

// isTerminal reports whether w is an interactive terminal. The `.(*os.File)`
// is a type assertion: it checks whether the io.Writer interface value holds
// an *os.File underneath (in tests it holds a bytes.Buffer instead).
func isTerminal(w any) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(int(f.Fd())) //nolint:gosec // Fd fits in int on Linux
}
