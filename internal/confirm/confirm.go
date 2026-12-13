// Package confirm implements the shared preview → confirm → execute flow that
// every destructive Toolwright action goes through (PLAN.md §4):
//
//  1. A tool builds a Plan (what would change, and the estimated impact).
//  2. The CLI renders the plan.
//  3. Decide: --dry-run stops here; --yes skips the prompt; non-interactive
//     sessions without --yes are refused; otherwise the user is asked.
//  4. Execute runs the chosen actions one by one and reports each result.
//
// The package has no UI dependency: prompting happens through the Prompter
// interface, so the CLI can use a terminal form and tests a fake.
package confirm

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/shariffcc/toolwright/internal/apperr"
)

// Kind is the type of change an action makes.
type Kind string

// Action kinds.
const (
	KindDelete Kind = "delete" // remove files/dirs
	KindKill   Kind = "kill"   // signal a process
	KindExec   Kind = "exec"   // run a command (apt-get clean, git pull...)
	KindWrite  Kind = "write"  // create or overwrite a file
)

// Action is one change in a plan.
type Action struct {
	// ID is stable for the same tool, kind and target ("clean.apt-cache",
	// "ports.kill.pid-1234"). Audit entries and the future MCP plan-token
	// flow refer to actions by ID.
	ID          string `json:"id"`
	Kind        Kind   `json:"kind"`
	Target      string `json:"target"`
	Description string `json:"description"`
	// Bytes is the estimated space freed, 0 if not applicable/unknown.
	Bytes int64 `json:"bytes,omitempty"`
	// Blocked explains why the action cannot run now (e.g. "needs sudo").
	// Blocked actions are shown in the plan but never executed.
	Blocked string `json:"blocked,omitempty"`
	// OptIn actions run only when the user picks them in the interactive
	// multi-select, where they start unselected. --yes and a yes/no prompt
	// never run them, and they don't count in TotalBytes.
	OptIn bool `json:"opt_in,omitempty"`
}

// Plan is a JSON-serializable list of actions.
type Plan struct {
	Tool    string   `json:"tool"`
	Summary string   `json:"summary"`
	Actions []Action `json:"actions"`
}

// Runnable returns the actions that are not blocked.
func (p Plan) Runnable() []Action {
	var out []Action
	for _, a := range p.Actions {
		if a.Blocked == "" {
			out = append(out, a)
		}
	}
	return out
}

// Defaults returns the runnable actions that run without being picked
// explicitly: everything except blocked and opt-in actions.
func (p Plan) Defaults() []Action {
	var out []Action
	for _, a := range p.Runnable() {
		if !a.OptIn {
			out = append(out, a)
		}
	}
	return out
}

// TotalBytes sums the estimated bytes of the actions that run by default.
func (p Plan) TotalBytes() int64 {
	var n int64
	for _, a := range p.Defaults() {
		n += a.Bytes
	}
	return n
}

var idPart = regexp.MustCompile(`[^a-z0-9._-]+`)

// ID builds a stable action ID from parts: ID("ports", "kill", "pid-1234")
// returns "ports.kill.pid-1234". Parts are lower-cased and characters other
// than a-z, 0-9, '.', '_' and '-' become '-', so paths are safe to use.
func ID(parts ...string) string {
	clean := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.Trim(idPart.ReplaceAllString(strings.ToLower(p), "-"), "-")
		if p != "" {
			clean = append(clean, p)
		}
	}
	return strings.Join(clean, ".")
}

// Validate checks that IDs are present and unique.
func (p Plan) Validate() error {
	seen := make(map[string]bool, len(p.Actions))
	for _, a := range p.Actions {
		if a.ID == "" {
			return fmt.Errorf("plan %s: action %q has no ID", p.Tool, a.Description)
		}
		if seen[a.ID] {
			return fmt.Errorf("plan %s: duplicate action ID %q", p.Tool, a.ID)
		}
		seen[a.ID] = true
	}
	return nil
}

// Prompter asks the user to approve a plan.
type Prompter interface {
	// Confirm asks a yes/no question.
	Confirm(ctx context.Context, question string) (bool, error)
	// Select shows a multi-select list and returns the IDs the user kept.
	// Every action starts selected except OptIn ones, which start
	// unselected.
	Select(ctx context.Context, title string, actions []Action) ([]string, error)
}

// Options control Decide.
type Options struct {
	DryRun      bool
	Yes         bool
	Interactive bool // stdin is a terminal and output is not --json
	MultiSelect bool // let the user pick individual actions
	Prompter    Prompter
}

// Decision is the outcome of Decide.
type Decision int

// Possible decisions.
const (
	NothingToDo Decision = iota // no runnable actions
	DryRun                      // --dry-run: show the plan, change nothing
	Proceed                     // run the returned actions
)

// ErrUserAborted is returned by Prompter implementations when the user
// cancels (Ctrl-C / Esc) instead of answering.
var ErrUserAborted = errors.New("aborted by user")

// Decide applies the confirmation rules and returns which actions to run.
// OptIn actions are only ever returned when picked in the multi-select.
func Decide(ctx context.Context, p Plan, o Options) (Decision, []Action, error) {
	if err := p.Validate(); err != nil {
		return NothingToDo, nil, err
	}
	runnable, defaults := p.Runnable(), p.Defaults()
	hasOptIn := len(defaults) < len(runnable)
	switch {
	case len(runnable) == 0:
		return NothingToDo, nil, nil
	case o.DryRun:
		return DryRun, nil, nil
	case o.Yes:
		if len(defaults) == 0 {
			return NothingToDo, nil, nil // only opt-in actions: --yes never runs them
		}
		return Proceed, defaults, nil
	case !o.Interactive || o.Prompter == nil:
		if len(defaults) == 0 {
			return NothingToDo, nil, nil
		}
		// Never prompt or hang in scripts, pipes, CI or agent sessions.
		return NothingToDo, nil, apperr.New(apperr.CodeConfirmationRequired,
			"confirmation required: re-run with --yes to proceed (or --dry-run to preview)")
	}

	// Opt-in actions need the picker, even for a single action.
	if (o.MultiSelect && len(runnable) > 1) || hasOptIn {
		ids, err := o.Prompter.Select(ctx, fmt.Sprintf("Select actions to run (%d available)", len(runnable)), runnable)
		if err != nil {
			return NothingToDo, nil, promptErr(err)
		}
		chosen := pick(runnable, ids)
		if len(chosen) == 0 {
			return NothingToDo, nil, apperr.New(apperr.CodeAborted, "nothing selected")
		}
		return Proceed, chosen, nil
	}

	question := fmt.Sprintf("Run %d action(s)?", len(defaults))
	if len(defaults) == 1 {
		question = fmt.Sprintf("%s?", defaults[0].Description)
	}
	ok, err := o.Prompter.Confirm(ctx, question)
	if err != nil {
		return NothingToDo, nil, promptErr(err)
	}
	if !ok {
		return NothingToDo, nil, apperr.New(apperr.CodeAborted, "aborted: nothing was changed")
	}
	return Proceed, defaults, nil
}

func promptErr(err error) error {
	if errors.Is(err, ErrUserAborted) || errors.Is(err, context.Canceled) {
		return apperr.New(apperr.CodeAborted, "aborted: nothing was changed")
	}
	return err
}

// pick returns the actions whose IDs are in ids, keeping plan order.
func pick(actions []Action, ids []string) []Action {
	want := make(map[string]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	var out []Action
	for _, a := range actions {
		if want[a.ID] {
			out = append(out, a)
		}
	}
	return out
}
