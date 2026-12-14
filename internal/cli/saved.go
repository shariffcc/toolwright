package cli

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/audit"
	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/tools/saved"
)

// savedNow is the clock for created/updated times; tests replace it.
var savedNow = time.Now

// ---------------------------------------------------------------------------
// tw save

func newSaveCmd(a *app) *cobra.Command {
	var description string
	cmd := &cobra.Command{
		Use:   "save <name> <command>",
		Short: "Save a command with {placeholders} to run later with tw run",
		Long: "Save a command under a name, e.g.\n" +
			"  tw save deploy \"ssh {host} 'cd app && git pull'\"\n" +
			"  tw run deploy host=prod\n" +
			"Placeholders are {name} or {name:default}. Values given to tw run are\n" +
			"never parsed by the shell. A placeholder inside single quotes is refused.\n" +
			"Replacing an existing name asks first and shows old and new.\n" +
			"Stored in ~/.config/toolwright/commands.toml (mode 0600).",
		Args: usageArgs(cobra.ExactArgs(2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			descSet := cmd.Flags().Changed("description")
			return a.savedSave(cmd.Context(), args[0], args[1], description, descSet)
		},
	}
	cmd.Flags().StringVar(&description, "description", "", "what the command does (kept on replace when not given)")
	return cmd
}

// savedSaveResult is `data` for a new name (a replace prints the plan's
// outcome instead, like every confirm flow).
type savedSaveResult struct {
	Name        string        `json:"name"`
	Command     string        `json:"command"`
	Description string        `json:"description,omitempty"`
	Params      []saved.Param `json:"params"`
	Path        string        `json:"path"`
	Created     bool          `json:"created"`
	Unchanged   bool          `json:"unchanged,omitempty"`
	DryRun      bool          `json:"dry_run"`
}

func (a *app) savedSave(ctx context.Context, name, command, desc string, descSet bool) error {
	if err := saved.ValidName(name); err != nil {
		return savedUsage(err)
	}
	tmpl, err := saved.Parse(command)
	if err != nil {
		return savedUsage(err)
	}
	store, err := a.savedStore()
	if err != nil {
		return err
	}
	entries, err := savedLoad(store)
	if err != nil {
		return err
	}

	now := savedNow().UTC().Truncate(time.Second)
	entry := saved.Entry{Name: name, Command: command, Description: desc, Created: now, Updated: now}
	old, exists := saved.Find(entries, name)
	if exists {
		if !descSet {
			entry.Description = old.Description
		}
		if !old.Created.IsZero() {
			entry.Created = old.Created
		}
	}
	res := savedSaveResult{
		Name: name, Command: command, Description: entry.Description,
		Params: savedParams(tmpl), Path: store.Path, DryRun: a.flags.DryRun,
	}

	switch {
	case exists && old.Command == entry.Command && old.Description == entry.Description:
		res.Unchanged = true
		return a.emit(result{Data: res, Human: func(r *output.Renderer) {
			r.Note("%s is already saved with this command", name)
		}})
	case exists:
		return a.runPlan(ctx, savedReplacePlan(old, entry), func(context.Context, confirm.Action) error {
			return savedReplace(store, old, entry)
		}, false)
	}

	// A new name destroys nothing, so no confirmation is needed, but
	// --dry-run is still honoured.
	if !a.flags.DryRun {
		if err := savedReplace(store, saved.Entry{}, entry); err != nil {
			return err
		}
		res.Created = true
	}
	return a.emit(result{Data: res, Human: func(r *output.Renderer) {
		if res.DryRun {
			r.Note("dry run: would save %s", name)
			return
		}
		r.Success("saved %s; run it with: %s", name, savedRunHint(name, res.Params))
	}})
}

func savedReplacePlan(old, entry saved.Entry) confirm.Plan {
	desc := "replace " + entry.Name + ": " + savedOneLine(old.Command) + " → " + savedOneLine(entry.Command)
	if old.Description != entry.Description {
		desc += fmt.Sprintf(" (description: %q → %q)", old.Description, entry.Description)
	}
	return confirm.Plan{
		Tool:    "save",
		Summary: "replace saved command " + entry.Name,
		Actions: []confirm.Action{{
			ID:          confirm.ID("save", "replace", entry.Name),
			Kind:        confirm.KindWrite,
			Target:      entry.Name,
			Description: desc,
		}},
	}
}

// savedReplace re-reads the store right before writing and checks that the
// entry is still what the plan showed (old; zero for a new name), so a
// change made in between is never overwritten unseen.
func savedReplace(store saved.Store, old, entry saved.Entry) error {
	entries, err := store.Load()
	if err != nil {
		return err
	}
	cur, exists := saved.Find(entries, entry.Name)
	switch {
	case old.Name == "" && exists:
		return fmt.Errorf("%s was saved by something else in the meantime; run tw save again", entry.Name)
	case old.Name != "" && (!exists || cur.Command != old.Command || cur.Description != old.Description):
		return fmt.Errorf("%s changed since the plan was shown; run tw save again", entry.Name)
	}
	out := make([]saved.Entry, 0, len(entries)+1)
	for _, e := range entries {
		if e.Name != entry.Name {
			out = append(out, e)
		}
	}
	return store.Save(append(out, entry))
}

// ---------------------------------------------------------------------------
// tw run

func newRunCmd(a *app) *cobra.Command {
	return &cobra.Command{
		Use:   "run <name> [key=value...]",
		Short: "Run a saved command, filling in its placeholders",
		Long: "Run a command saved with tw save. Each key=value fills the placeholder\n" +
			"{key}; values reach the command as single literal arguments and are never\n" +
			"parsed by the shell. The resolved command is printed to stderr, then run\n" +
			"with your terminal attached; tw exits with the command's own exit status.\n" +
			"--dry-run only prints the command. --json captures stdout and stderr\n" +
			"(1 MiB each) into the envelope with exit_code.",
		Args: usageArgs(cobra.MinimumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.savedRun(cmd.Context(), args[0], args[1:])
		},
	}
}

// savedRunResult is `data` for tw run.
type savedRunResult struct {
	Name string `json:"name"`
	saved.Resolved
	DryRun bool `json:"dry_run"`
	// Captured output, only with --json and not with --dry-run. A pointer
	// so that a dry run has no exit_code at all rather than a false 0.
	*saved.Captured
}

// runExitError carries a saved command's non-zero exit status out of
// RunE. PLAN §4: tw run exits with the command's own status, which can be
// any number from 1 to 255, while apperr.ExitCode only knows tw's own
// codes. execute() in root.go must check for it first (see runExitStatus).
//
// The command has already reported its own failure on stderr, so this is
// not an error message for the user; in --json mode the envelope (written
// by emit) has ok: true and the status in data.exit_code.
type runExitError struct{ code int }

func (e *runExitError) Error() string {
	return "the command exited with status " + strconv.Itoa(e.code)
}

// runExitStatus reports the exit status tw should use when err came from
// `tw run`. execute() in root.go calls it before reporting any error.
func runExitStatus(err error) (int, bool) {
	var re *runExitError
	if errors.As(err, &re) {
		return re.code, true
	}
	return 0, false
}

func (a *app) savedRun(ctx context.Context, name string, kv []string) error {
	store, err := a.savedStore()
	if err != nil {
		return err
	}
	entries, err := savedLoad(store)
	if err != nil {
		return err
	}
	entry, ok := saved.Find(entries, name)
	if !ok {
		return apperr.New(apperr.CodeNotFound, "no saved command %q (see tw saved)", name)
	}
	// Parsed again: commands.toml may have been edited by hand.
	tmpl, err := saved.Parse(entry.Command)
	if err != nil {
		return apperr.Usage("saved command %s: %v (fix it with tw save %s ...)", name, err, name)
	}
	values, err := saved.ParseValues(kv)
	if err != nil {
		return savedUsage(err)
	}
	resolved, err := tmpl.Resolve(values)
	if err != nil {
		var missing *saved.MissingError
		if errors.As(err, &missing) {
			return apperr.Usage("%v; usage: %s", err, savedRunHint(name, savedParams(tmpl)))
		}
		return savedUsage(err)
	}

	res := savedRunResult{Name: name, Resolved: resolved, DryRun: a.flags.DryRun}
	if a.flags.DryRun {
		return a.emit(result{Data: res, Human: func(r *output.Renderer) {
			r.Line("%s", resolved.Display)
			r.Note("dry run: not run")
		}})
	}

	if a.out.Mode() == output.ModeJSON {
		captured, err := saved.Capture(ctx, resolved, a.stdin, saved.CaptureLimit)
		if err != nil {
			return apperr.Wrap(apperr.CodeInternal, err, "could not start %s", saved.Shell)
		}
		res.Captured = &captured
		a.savedAudit(name, captured.ExitCode)
		if err := a.emit(result{Data: res}); err != nil {
			return err
		}
		return savedExitErr(captured.ExitCode)
	}

	a.out.Note("$ %s", resolved.Display)
	code, err := saved.Exec(ctx, resolved, saved.Stdio{In: a.stdin, Out: a.stdout, Err: a.stderr})
	if err != nil {
		return apperr.Wrap(apperr.CodeInternal, err, "could not start %s", saved.Shell)
	}
	a.savedAudit(name, code)
	return savedExitErr(code)
}

func savedExitErr(code int) error {
	if code == 0 {
		return nil
	}
	return &runExitError{code: code}
}

// savedAudit records that a saved command ran: its name and exit status,
// never the values (they may be secrets).
func (a *app) savedAudit(name string, code int) {
	w := a.auditWriter()
	if w == nil {
		return
	}
	e := audit.Entry{
		Caller: "cli", Tool: "run", Action: confirm.ID("run", "exec", name), Kind: string(confirm.KindExec),
		Target: name, Result: string(confirm.StatusDone), User: a.id.Username, Sudo: a.id.SudoUser != "",
	}
	if code != 0 {
		e.Result, e.Error = string(confirm.StatusFailed), "exit status "+strconv.Itoa(code)
	}
	if err := w.Write(e); err != nil {
		a.out.Warn("could not write audit log: %v", err)
	}
}

// ---------------------------------------------------------------------------
// tw saved, tw saved rm

func newSavedCmd(a *app) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "saved",
		Short: "List saved commands (tw saved rm <name> removes one)",
		Args:  usageArgs(cobra.NoArgs),
		RunE: func(*cobra.Command, []string) error {
			rep, err := a.savedList()
			if err != nil {
				return err
			}
			return a.emit(result{Data: rep, Human: func(r *output.Renderer) { renderSaved(r, rep) }})
		},
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "rm <name>",
		Short: "Remove a saved command (asks first)",
		Args:  usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.savedRemove(cmd.Context(), args[0])
		},
	})
	return cmd
}

// savedCommand is one row of tw saved.
type savedCommand struct {
	saved.Entry
	Params []saved.Param `json:"params"`
}

// savedReport is `data` for tw saved.
type savedReport struct {
	Path     string         `json:"path"`
	Commands []savedCommand `json:"commands"`
}

func (a *app) savedList() (savedReport, error) {
	store, err := a.savedStore()
	if err != nil {
		return savedReport{}, err
	}
	entries, err := savedLoad(store)
	if err != nil {
		return savedReport{}, err
	}
	rep := savedReport{Path: store.Path, Commands: make([]savedCommand, 0, len(entries))}
	for _, e := range entries {
		c := savedCommand{Entry: e, Params: []saved.Param{}}
		// A hand-edited entry that no longer parses is still listed;
		// tw run reports what is wrong with it.
		if tmpl, err := saved.Parse(e.Command); err == nil {
			c.Params = savedParams(tmpl)
		}
		rep.Commands = append(rep.Commands, c)
	}
	return rep, nil
}

func renderSaved(r *output.Renderer, rep savedReport) {
	if len(rep.Commands) == 0 {
		r.Note("no saved commands yet: tw save <name> \"<command>\"")
		return
	}
	rows := make([][]string, 0, len(rep.Commands))
	for _, c := range rep.Commands {
		rows = append(rows, []string{c.Name, shorten(savedOneLine(c.Command), 60), dash(savedParamList(c.Params)), dash(c.Description)})
	}
	r.Table(output.Table{Headers: []string{"Name", "Command", "Placeholders", "Description"}, Rows: rows})
}

func (a *app) savedRemove(ctx context.Context, name string) error {
	if err := saved.ValidName(name); err != nil {
		return savedUsage(err)
	}
	store, err := a.savedStore()
	if err != nil {
		return err
	}
	entries, err := savedLoad(store)
	if err != nil {
		return err
	}
	old, ok := saved.Find(entries, name)
	if !ok {
		return apperr.New(apperr.CodeNotFound, "no saved command %q (see tw saved)", name)
	}
	plan := confirm.Plan{
		Tool:    "saved",
		Summary: "remove saved command " + name,
		Actions: []confirm.Action{{
			ID:          confirm.ID("saved", "rm", name),
			Kind:        confirm.KindDelete,
			Target:      name,
			Description: "remove " + name + ": " + savedOneLine(old.Command),
		}},
	}
	return a.runPlan(ctx, plan, func(context.Context, confirm.Action) error {
		// Re-check right before acting: remove only what the plan showed.
		entries, err := store.Load()
		if err != nil {
			return err
		}
		cur, ok := saved.Find(entries, name)
		if !ok || cur.Command != old.Command {
			return fmt.Errorf("%s changed since the plan was shown; run tw saved rm again", name)
		}
		out := make([]saved.Entry, 0, len(entries))
		for _, e := range entries {
			if e.Name != name {
				out = append(out, e)
			}
		}
		return store.Save(out)
	}, false)
}

// ---------------------------------------------------------------------------
// shared helpers

// savedStore returns the store in the user's config dir (the sudo user's
// under sudo, owned by them).
func (a *app) savedStore() (saved.Store, error) {
	if a.idErr != nil {
		return saved.Store{}, a.idErr
	}
	s := saved.Store{Path: filepath.Join(a.id.ConfigDir(a.getenv), "toolwright", saved.FileName)}
	if a.id.SudoUser != "" {
		uid, err1 := strconv.Atoi(a.getenv("SUDO_UID"))
		gid, err2 := strconv.Atoi(a.getenv("SUDO_GID"))
		if err1 == nil && err2 == nil {
			s.Owner = &saved.Owner{UID: uid, GID: gid}
		}
	}
	return s, nil
}

func savedLoad(store saved.Store) ([]saved.Entry, error) {
	entries, err := store.Load()
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeInternal, err, "cannot read saved commands")
	}
	return entries, nil
}

// savedUsage turns the saved package's input errors into usage errors.
func savedUsage(err error) error {
	if saved.IsUsage(err) {
		return apperr.Usage("%s", err.Error())
	}
	return err
}

func savedParams(t saved.Template) []saved.Param {
	if t.Params == nil {
		return []saved.Param{}
	}
	return t.Params
}

// savedParamList shows placeholders as "host, dir=app".
func savedParamList(params []saved.Param) string {
	parts := make([]string, len(params))
	for i, p := range params {
		parts[i] = p.Name
		if p.HasDefault {
			parts[i] += "=" + p.Default
		}
	}
	return strings.Join(parts, ", ")
}

// savedRunHint is the tw run line for a command: required values first.
func savedRunHint(name string, params []saved.Param) string {
	hint := "tw run " + name
	for _, p := range params {
		if p.HasDefault {
			hint += " [" + p.Name + "=...]"
		} else {
			hint += " " + p.Name + "=..."
		}
	}
	return hint
}

// savedOneLine shows a multi-line command on one line.
func savedOneLine(s string) string {
	return strings.ReplaceAll(s, "\n", "⏎ ")
}
