package confirm

import (
	"context"

	"github.com/shariffcc/toolwright/internal/apperr"
)

// Status of an executed action.
type Status string

// Action statuses.
const (
	StatusDone    Status = "done"
	StatusFailed  Status = "failed"
	StatusSkipped Status = "skipped" // not run (e.g. cancelled before reaching it)
)

// Result reports what happened to one action.
type Result struct {
	ID     string `json:"id"`
	Status Status `json:"status"`
	Error  string `json:"error,omitempty"`
	Bytes  int64  `json:"bytes,omitempty"` // estimated bytes freed by a done action

	// err is the original error. Lower-case (unexported) fields are invisible
	// outside this package and are skipped by encoding/json.
	err error
}

// Executor performs one action. Tools supply it alongside their Plan.
// A function type works well here: tools pass a closure that already knows
// their dependencies (filesystem, runner) without defining a new struct.
type Executor func(ctx context.Context, a Action) error

// Recorder receives each result, e.g. to append it to the audit log.
type Recorder func(a Action, r Result)

// Execute runs actions in order. A failing action does not stop the rest:
// each one is reported separately. If ctx is cancelled (Ctrl-C), the
// remaining actions are marked skipped and nothing new is started.
func Execute(ctx context.Context, actions []Action, run Executor, record Recorder) []Result {
	results := make([]Result, 0, len(actions))
	for _, a := range actions {
		r := Result{ID: a.ID}
		switch {
		case a.Blocked != "":
			r.Status, r.Error = StatusSkipped, a.Blocked
		case ctx.Err() != nil:
			r.Status, r.Error = StatusSkipped, "cancelled"
		default:
			if err := run(ctx, a); err != nil {
				r.Status, r.Error, r.err = StatusFailed, err.Error(), err
			} else {
				r.Status, r.Bytes = StatusDone, a.Bytes
			}
		}
		if record != nil && r.Status != StatusSkipped {
			record(a, r)
		}
		results = append(results, r)
	}
	return results
}

// Outcome is the JSON `data` of a destructive command.
type Outcome struct {
	Plan    Plan     `json:"plan"`
	DryRun  bool     `json:"dry_run"`
	Results []Result `json:"results"`
	Freed   int64    `json:"freed_bytes"`
}

// NewOutcome summarises results.
func NewOutcome(p Plan, dryRun bool, results []Result) Outcome {
	o := Outcome{Plan: p, DryRun: dryRun, Results: results}
	if o.Results == nil {
		o.Results = []Result{}
	}
	for _, r := range results {
		o.Freed += r.Bytes
	}
	return o
}

// Err turns failed results into an error (nil if everything succeeded), so
// the exit code reflects partial failure. If every failure was a permission
// problem, the code is permission_denied (exit 4, "try sudo").
func (o Outcome) Err() error {
	failed, perm := 0, 0
	for _, r := range o.Results {
		if r.Status != StatusFailed {
			continue
		}
		failed++
		if apperr.CodeOf(r.err) == apperr.CodePermissionDenied { // also matches fs.ErrPermission
			perm++
		}
	}
	switch {
	case failed == 0:
		return nil
	case perm == failed:
		return apperr.New(apperr.CodePermissionDenied, "%d action(s) failed: permission denied", failed)
	default:
		return apperr.New(apperr.CodeInternal, "%d of %d action(s) failed", failed, len(o.Results))
	}
}
