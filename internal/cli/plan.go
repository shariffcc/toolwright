package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"charm.land/huh/v2"

	"github.com/shariffcc/toolwright/internal/audit"
	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/units"
)

// runPlan is the single entry point for every destructive command:
// render plan → decide (dry-run / --yes / prompt) → execute → report.
func (a *app) runPlan(ctx context.Context, plan confirm.Plan, run confirm.Executor, multiSelect bool) error {
	return a.runPlanWarn(ctx, plan, run, multiSelect, nil)
}

// runPlanWarn is runPlan for commands that found problems while building
// the plan (e.g. clean's orphaned Trash entries). The caller has already
// shown them on stderr, so they are only added to the --json envelope here,
// where a script or agent would otherwise never see them.
func (a *app) runPlanWarn(ctx context.Context, plan confirm.Plan, run confirm.Executor, multiSelect bool, warnings []string) error {
	var jsonWarnings []string
	if a.out.Mode() == output.ModeJSON {
		jsonWarnings = warnings
	}
	if a.out.Mode() != output.ModeJSON {
		renderPlan(a.out, plan)
	}

	decision, chosen, err := confirm.Decide(ctx, plan, confirm.Options{
		DryRun:      a.flags.DryRun,
		Yes:         a.flags.Yes,
		Interactive: a.interactive(),
		MultiSelect: multiSelect,
		Prompter:    huhPrompter{in: a.stdin, out: a.stderr},
	})
	if err != nil {
		// Still include the plan, so a script or agent sees what needed approval.
		return a.emit(result{Warnings: jsonWarnings, Data: confirm.NewOutcome(plan, a.flags.DryRun, nil), Err: err})
	}

	switch decision {
	case confirm.NothingToDo:
		return a.emit(result{Warnings: jsonWarnings,
			Data:  confirm.NewOutcome(plan, a.flags.DryRun, nil),
			Human: func(r *output.Renderer) { r.Note("nothing to do") },
		})
	case confirm.DryRun:
		return a.emit(result{Warnings: jsonWarnings,
			Data:  confirm.NewOutcome(plan, true, nil),
			Human: func(r *output.Renderer) { r.Note("dry run: nothing was changed") },
		})
	}

	results := confirm.Execute(ctx, chosen, run, a.auditRecorder(plan.Tool))
	outcome := confirm.NewOutcome(plan, false, results)
	return a.emit(result{Warnings: jsonWarnings,
		Data:  outcome,
		Err:   outcome.Err(),
		Human: func(r *output.Renderer) { renderResults(r, plan, outcome) },
	})
}

// interactive reports whether we may prompt: stdin is a terminal and the
// output is meant for a human.
func (a *app) interactive() bool {
	return !a.flags.JSON && isTerminal(a.stdin)
}

// fullDockerID matches a full docker container or image ID.
var fullDockerID = regexp.MustCompile(`^(sha256:)?[0-9a-f]{64}$`)

// displayTarget shortens a full docker ID to the 12 characters docker
// shows, so the table stays readable. JSON and the audit log keep the full
// ID.
func displayTarget(t string) string {
	if fullDockerID.MatchString(t) {
		return strings.TrimPrefix(t, "sha256:")[:12]
	}
	return printableText(t)
}

// printableText escapes control characters (C0, DEL, C1) as \xNN, so a file
// name containing e.g. "\x1b[2J" cannot clear or rewrite the plan shown
// before a confirmation prompt. JSON output keeps the raw value.
func printableText(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 0x20 || (r >= 0x7f && r < 0xa0) {
			fmt.Fprintf(&b, "\\x%02x", r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func renderPlan(r *output.Renderer, p confirm.Plan) {
	title := "Plan"
	if p.Summary != "" {
		title += ": " + p.Summary
	}
	r.Title(title)

	rows := make([][]string, 0, len(p.Actions))
	for i, act := range p.Actions {
		size := ""
		if act.Bytes > 0 {
			size = units.FormatSize(act.Bytes)
		}
		note := r.Status(output.LevelOK, "ready")
		switch {
		case act.Blocked != "":
			note = r.Status(output.LevelWarn, act.Blocked)
		case act.OptIn:
			note = r.Status(output.LevelWarn, "opt-in: pick it in the picker")
		}
		rows = append(rows, []string{strconv.Itoa(i + 1), printableText(act.Description), displayTarget(act.Target), size, note})
	}
	r.Table(output.Table{Headers: []string{"#", "Action", "Target", "Size", "Status"}, Rows: rows})
	if total := p.TotalBytes(); total > 0 {
		r.Line("Estimated space freed: %s", units.FormatSize(total))
	}
}

func renderResults(r *output.Renderer, p confirm.Plan, o confirm.Outcome) {
	desc := make(map[string]string, len(p.Actions))
	for _, act := range p.Actions {
		desc[act.ID] = act.Description
	}
	for _, res := range o.Results {
		switch res.Status {
		case confirm.StatusDone:
			r.Line("%s %s", r.Status(output.LevelOK, "✓"), desc[res.ID])
		case confirm.StatusFailed:
			r.Line("%s %s: %s", r.Status(output.LevelBad, "✗"), desc[res.ID], res.Error)
		default:
			r.Line("%s %s (skipped: %s)", r.Status(output.LevelDim, "-"), desc[res.ID], res.Error)
		}
	}
	if o.Freed > 0 {
		r.Line("Freed about %s", units.FormatSize(o.Freed))
	}
}

// auditRecorder appends each executed action to the audit log. A failure to
// write the log is reported once as a warning; it never blocks the action.
func (a *app) auditRecorder(tool string) confirm.Recorder {
	w := a.auditWriter()
	if w == nil {
		return nil
	}
	warned := false
	return func(act confirm.Action, res confirm.Result) {
		err := w.Write(audit.Entry{
			Caller: "cli", Tool: tool, Action: act.ID, Kind: string(act.Kind),
			Target: act.Target, Result: string(res.Status), Error: res.Error,
			User: a.id.Username, Sudo: a.id.SudoUser != "",
		})
		if err != nil && !warned {
			warned = true
			a.out.Warn("could not write audit log: %v", err)
		}
	}
}

// auditWriter returns the writer for the user's audit log, or nil when the
// user could not be determined.
func (a *app) auditWriter() *audit.Writer {
	if a.idErr != nil {
		return nil
	}
	path := filepath.Join(a.id.StateDir(a.getenv), "toolwright", "audit.jsonl")
	var owner *audit.Owner
	if a.id.SudoUser != "" {
		uid, err1 := strconv.Atoi(a.getenv("SUDO_UID"))
		gid, err2 := strconv.Atoi(a.getenv("SUDO_GID"))
		if err1 == nil && err2 == nil {
			owner = &audit.Owner{UID: uid, GID: gid}
		}
	}
	return audit.NewWriter(path, owner)
}

// huhPrompter asks questions with charm's huh forms, drawn on stderr so that
// stdout stays clean for data.
type huhPrompter struct {
	in  io.Reader
	out io.Writer
	// startEmpty starts the multi-select with nothing picked. By default
	// every item starts picked (tw clean's preview is the selection); for
	// tw disk, which lists arbitrary directories, the user must opt in.
	startEmpty bool
}

func (h huhPrompter) Confirm(ctx context.Context, question string) (bool, error) {
	ok := false
	form := huh.NewForm(huh.NewGroup(
		huh.NewConfirm().Title(question).Affirmative("Yes").Negative("No").Value(&ok),
	)).WithInput(h.in).WithOutput(h.out)
	return ok, huhErr(form.RunWithContext(ctx))
}

func (h huhPrompter) Select(ctx context.Context, title string, actions []confirm.Action) ([]string, error) {
	opts := make([]huh.Option[string], 0, len(actions))
	for _, act := range actions {
		label := act.Description
		if act.Bytes > 0 {
			label += " (" + units.FormatSize(act.Bytes) + ")"
		}
		if act.OptIn {
			label += " [opt-in]"
		}
		opts = append(opts, huh.NewOption(label, act.ID).Selected(h.preselected(act)))
	}
	var ids []string
	form := huh.NewForm(huh.NewGroup(
		huh.NewMultiSelect[string]().Title(title).Options(opts...).Value(&ids),
	)).WithInput(h.in).WithOutput(h.out)
	return ids, huhErr(form.RunWithContext(ctx))
}

// preselected reports whether an action starts picked in the multi-select.
// Opt-in actions (e.g. kernel metapackages) always start unpicked.
func (h huhPrompter) preselected(act confirm.Action) bool {
	return !h.startEmpty && !act.OptIn
}

// huhErr translates huh's abort error into the confirm package's, so the
// confirm package doesn't need to know which UI library is used.
func huhErr(err error) error {
	if errors.Is(err, huh.ErrUserAborted) {
		return confirm.ErrUserAborted
	}
	return err
}
