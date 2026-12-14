package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"charm.land/huh/v2"
	"github.com/spf13/cobra"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/tools/history"
)

type historyFlags struct {
	limit  int
	copy   bool
	list   bool
	shells []string
}

func newHistoryCmd(a *app) *cobra.Command {
	var f historyFlags
	cmd := &cobra.Command{
		Use:   "history [query...]",
		Short: "Search your bash, zsh and fish history; pick a command",
		Long: "Your shell history (bash, zsh and fish together), without duplicates,\n" +
			"newest first, filtered by query (case-insensitive; every word must match,\n" +
			"letters in order also match). Secrets are shown redacted.\n" +
			"On a terminal a picker opens and the chosen command is printed to stdout,\n" +
			"so $(tw history docker) works. --list prints the list instead.\n" +
			"--copy also puts the command on the clipboard (wl-copy, xclip or xsel).",
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.history(cmd.Context(), strings.Join(args, " "), f)
		},
	}
	cmd.Flags().IntVar(&f.limit, "limit", history.DefaultLimit, "at most this many commands (0 = all)")
	cmd.Flags().BoolVar(&f.copy, "copy", false, "also copy the chosen command (without a picker: the first one) to the clipboard")
	cmd.Flags().BoolVar(&f.list, "list", false, "print the list even on a terminal (no picker)")
	cmd.Flags().StringSliceVar(&f.shells, "shell", nil, "only these shells: bash, zsh, fish (repeatable)")
	return cmd
}

// historyResult is `data` for tw history.
type historyResult struct {
	history.Report
	// CopiedWith names the clipboard tool used by --copy.
	CopiedWith string `json:"copied_with,omitempty"`
}

// historyUsePicker decides whether to open the picker: the user can answer
// (stdin is a terminal, not --json) and can see it (stderr is a terminal,
// where it is drawn). stdout is deliberately not checked: in
// $(tw history docker) stdout is a pipe, and that is the case the picker
// is for. A variable so tests can turn the picker on.
var historyUsePicker = func(a *app) bool {
	return a.interactive() && isTerminal(a.stderr)
}

// historyPick shows the picker and returns the index of the chosen entry.
// A variable so tests can replace the UI.
var historyPick = func(ctx context.Context, in io.Reader, out io.Writer, rep history.Report) (int, error) {
	opts := make([]huh.Option[int], len(rep.Entries))
	for i, e := range rep.Entries {
		opts[i] = huh.NewOption(shorten(savedOneLine(e.Command), 150), i)
	}
	title := "Shell history"
	if rep.Query != "" {
		title += ": " + rep.Query
	}
	choice := 0
	form := huh.NewForm(huh.NewGroup(
		huh.NewSelect[int]().Title(title).Options(opts...).Height(15).Value(&choice),
	)).WithInput(in).WithOutput(out)
	return choice, huhErr(form.RunWithContext(ctx))
}

func (a *app) history(ctx context.Context, query string, f historyFlags) error {
	if f.limit < 0 {
		return apperr.Usage("--limit must be 0 (all) or more")
	}
	for _, s := range f.shells {
		if s != history.Bash && s != history.Zsh && s != history.Fish {
			return apperr.Usage("unknown shell %q: use bash, zsh or fish", s)
		}
	}
	if a.idErr != nil {
		return a.idErr
	}

	getenv := a.getenv
	if a.id.SudoUser != "" {
		// Under sudo these variables come from root's environment (or are
		// passed through from the user's, unreliably); the sudo user's
		// default locations are used instead.
		getenv = func(k string) string {
			switch k {
			case "HISTFILE", "ZDOTDIR", "XDG_DATA_HOME":
				return ""
			}
			return a.getenv(k)
		}
	}
	sources := history.DefaultSources(a.id.Home, getenv)
	rep, warnings := history.Read(history.Deps{ReadFile: a.fs.ReadFile}, sources,
		history.Options{Query: query, Limit: f.limit, Shells: f.shells})

	if !f.list && len(rep.Entries) > 0 && historyUsePicker(a) {
		return a.historyPicked(ctx, rep, warnings, f.copy)
	}

	res := historyResult{Report: rep}
	if f.copy && len(rep.Entries) == 0 {
		warnings = append(warnings, "nothing to copy")
	} else if f.copy {
		tool, err := a.historyCopy(ctx, rep.Entries[0].Command)
		if err != nil {
			warnings = append(warnings, err.Error())
		}
		res.CopiedWith = tool
	}
	return a.emit(result{Data: res, Warnings: warnings, Human: func(r *output.Renderer) { renderHistory(r, res) }})
}

// historyPicked runs the picker and prints only the chosen command to
// stdout (with a newline), so it can be captured with $(...).
func (a *app) historyPicked(ctx context.Context, rep history.Report, warnings []string, copyIt bool) error {
	for _, w := range warnings {
		a.out.Warn("%s", w)
	}
	i, err := historyPick(ctx, a.stdin, a.stderr, rep)
	if err != nil {
		return apperr.Wrap(apperr.CodeAborted, err, "no command picked")
	}
	if i < 0 || i >= len(rep.Entries) {
		return apperr.New(apperr.CodeAborted, "no command picked")
	}
	chosen := rep.Entries[i].Command
	if copyIt {
		if tool, err := a.historyCopy(ctx, chosen); err != nil {
			a.out.Warn("%s", err.Error())
		} else {
			a.out.Note("copied with %s", tool)
		}
	}
	_, err = fmt.Fprintln(a.stdout, chosen)
	return err
}

// renderHistory prints one command per line, newest first, so the list
// works with grep, head or fzf. A multi-line command is shown on one line
// (--json has it as is).
func renderHistory(r *output.Renderer, res historyResult) {
	if len(res.Entries) == 0 {
		r.Note("no matching commands")
		return
	}
	for _, e := range res.Entries {
		r.Line("%s", savedOneLine(e.Command))
	}
	if res.Matched > len(res.Entries) {
		r.Note("showing %d of %d; use --limit to see more", len(res.Entries), res.Matched)
	}
	if res.CopiedWith != "" {
		r.Note("copied the first command with %s", res.CopiedWith)
	}
}

// historyClipboard is one clipboard program and its arguments. Each reads
// the text from stdin.
type historyClipboard struct {
	name    string
	args    []string
	display string // the environment variable its session needs
}

var historyClipboards = []historyClipboard{
	{"wl-copy", nil, "WAYLAND_DISPLAY"},
	{"xclip", []string{"-selection", "clipboard"}, "DISPLAY"},
	{"xsel", []string{"--clipboard", "--input"}, "DISPLAY"},
}

// historyCopy puts text on the clipboard with the first installed tool
// whose display server is running. It returns the tool's name, or an
// error suitable as a warning.
func (a *app) historyCopy(ctx context.Context, text string) (string, error) {
	installed := false
	for _, c := range historyClipboards {
		path, err := a.runner.LookPath(c.name)
		if err != nil {
			continue
		}
		installed = true
		if a.getenv(c.display) == "" {
			continue
		}
		if err := historyPipeTo(ctx, path, c.args, text); err != nil {
			return "", fmt.Errorf("could not copy with %s: %w", c.name, err)
		}
		return c.name, nil
	}
	if installed {
		return "", errors.New("could not copy: no graphical session (WAYLAND_DISPLAY and DISPLAY are not set)")
	}
	return "", errors.New("could not copy: install wl-clipboard (Wayland), xclip or xsel (X11)")
}

// historyClipboardTimeout bounds a clipboard tool.
const historyClipboardTimeout = 5 * time.Second

// historyPipeTo runs a program with text on its stdin. The text is never
// an argument: arguments are visible to every user in ps and /proc.
// platform.Runner cannot feed stdin, hence this small helper.
//
// wl-copy and xclip fork a background process that keeps serving the
// clipboard. Its stdout and stderr are left unset (/dev/null), never
// pipes: a pipe would stay open in that background process and Wait
// would hang until it exits.
func historyPipeTo(ctx context.Context, path string, args []string, text string) error {
	ctx, cancel := context.WithTimeout(ctx, historyClipboardTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Stdin = strings.NewReader(text)
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return errors.New("exit status " + strconv.Itoa(ee.ExitCode()))
		}
		return err
	}
	return nil
}
