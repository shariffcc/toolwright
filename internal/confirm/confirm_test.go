package confirm

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
)

// fakePrompter answers prompts with fixed values and counts how often it was
// asked, so tests can prove that --yes / --dry-run never prompt.
type fakePrompter struct {
	answer   bool
	selected []string
	err      error
	asked    int
}

func (f *fakePrompter) Confirm(context.Context, string) (bool, error) {
	f.asked++
	return f.answer, f.err
}

func (f *fakePrompter) Select(context.Context, string, []Action) ([]string, error) {
	f.asked++
	return f.selected, f.err
}

func samplePlan() Plan {
	return Plan{Tool: "clean", Actions: []Action{
		{ID: ID("clean", "apt-cache"), Kind: KindExec, Description: "apt-get clean", Bytes: 100},
		{ID: ID("clean", "npm-cache"), Kind: KindDelete, Description: "npm cache", Bytes: 50},
		{ID: ID("clean", "journal"), Kind: KindExec, Description: "vacuum journal", Bytes: 999, Blocked: "needs sudo"},
	}}
}

func TestID(t *testing.T) {
	assert.Equal(t, "ports.kill.pid-1234", ID("ports", "kill", "pid-1234"))
	assert.Equal(t, "disk.delete.home-me-proj-node_modules", ID("disk", "delete", "/home/me/proj/node_modules"))
	assert.Equal(t, "clean.apt", ID("Clean", "", "APT"))
}

func TestPlanHelpers(t *testing.T) {
	p := samplePlan()
	assert.Len(t, p.Runnable(), 2)
	assert.Equal(t, int64(150), p.TotalBytes(), "blocked actions don't count")

	p.Actions = append(p.Actions, Action{ID: "clean.apt-cache"})
	assert.ErrorContains(t, p.Validate(), "duplicate")
}

func TestDecide(t *testing.T) {
	ctx := context.Background()

	t.Run("dry run never prompts", func(t *testing.T) {
		pr := &fakePrompter{answer: true}
		d, acts, err := Decide(ctx, samplePlan(), Options{DryRun: true, Yes: true, Interactive: true, Prompter: pr})
		require.NoError(t, err)
		assert.Equal(t, DryRun, d)
		assert.Empty(t, acts)
		assert.Zero(t, pr.asked)
	})

	t.Run("yes skips the prompt and excludes blocked actions", func(t *testing.T) {
		pr := &fakePrompter{}
		d, acts, err := Decide(ctx, samplePlan(), Options{Yes: true, Prompter: pr})
		require.NoError(t, err)
		assert.Equal(t, Proceed, d)
		assert.Len(t, acts, 2)
		assert.Zero(t, pr.asked)
	})

	t.Run("non-interactive without yes is refused", func(t *testing.T) {
		pr := &fakePrompter{answer: true}
		_, _, err := Decide(ctx, samplePlan(), Options{Interactive: false, Prompter: pr})
		assert.Equal(t, apperr.CodeConfirmationRequired, apperr.CodeOf(err))
		assert.Equal(t, apperr.ExitAborted, apperr.ExitCode(err))
		assert.Zero(t, pr.asked, "must not prompt when not interactive")
	})

	t.Run("user says no", func(t *testing.T) {
		_, _, err := Decide(ctx, samplePlan(), Options{Interactive: true, Prompter: &fakePrompter{answer: false}})
		assert.Equal(t, apperr.CodeAborted, apperr.CodeOf(err))
	})

	t.Run("user presses ctrl-c", func(t *testing.T) {
		_, _, err := Decide(ctx, samplePlan(), Options{Interactive: true, Prompter: &fakePrompter{err: ErrUserAborted}})
		assert.Equal(t, apperr.CodeAborted, apperr.CodeOf(err))
	})

	t.Run("user says yes", func(t *testing.T) {
		d, acts, err := Decide(ctx, samplePlan(), Options{Interactive: true, Prompter: &fakePrompter{answer: true}})
		require.NoError(t, err)
		assert.Equal(t, Proceed, d)
		assert.Len(t, acts, 2)
	})

	t.Run("multi-select keeps only chosen", func(t *testing.T) {
		pr := &fakePrompter{selected: []string{"clean.npm-cache", "clean.journal"}}
		_, acts, err := Decide(ctx, samplePlan(), Options{Interactive: true, MultiSelect: true, Prompter: pr})
		require.NoError(t, err)
		require.Len(t, acts, 1, "a blocked action can't be smuggled in via selection")
		assert.Equal(t, "clean.npm-cache", acts[0].ID)
	})

	t.Run("multi-select nothing chosen aborts", func(t *testing.T) {
		_, _, err := Decide(ctx, samplePlan(), Options{Interactive: true, MultiSelect: true, Prompter: &fakePrompter{}})
		assert.Equal(t, apperr.CodeAborted, apperr.CodeOf(err))
	})

	t.Run("nothing runnable", func(t *testing.T) {
		p := Plan{Tool: "x", Actions: []Action{{ID: "x.a", Blocked: "needs sudo"}}}
		d, _, err := Decide(ctx, p, Options{Yes: true})
		require.NoError(t, err)
		assert.Equal(t, NothingToDo, d)
	})
}

func TestExecute(t *testing.T) {
	acts := samplePlan().Actions
	var ran []string
	var recorded []string

	run := func(_ context.Context, a Action) error {
		ran = append(ran, a.ID)
		if a.ID == "clean.npm-cache" {
			return fmt.Errorf("rm: %w", fs.ErrPermission)
		}
		return nil
	}
	results := Execute(context.Background(), acts, run, func(a Action, r Result) {
		recorded = append(recorded, a.ID+"="+string(r.Status))
	})

	assert.Equal(t, []string{"clean.apt-cache", "clean.npm-cache"}, ran, "blocked action never runs")
	assert.Equal(t, []string{"clean.apt-cache=done", "clean.npm-cache=failed"}, recorded)
	require.Len(t, results, 3)
	assert.Equal(t, StatusSkipped, results[2].Status)

	out := NewOutcome(samplePlan(), false, results)
	assert.Equal(t, int64(100), out.Freed)
	assert.Equal(t, apperr.CodePermissionDenied, apperr.CodeOf(out.Err()))
}

func TestExecuteStopsStartingWorkAfterCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	acts := []Action{{ID: "a"}, {ID: "b"}, {ID: "c"}}
	n := 0
	results := Execute(ctx, acts, func(context.Context, Action) error {
		n++
		cancel() // simulate Ctrl-C during the first action
		return nil
	}, nil)

	assert.Equal(t, 1, n)
	assert.Equal(t, StatusDone, results[0].Status)
	assert.Equal(t, StatusSkipped, results[1].Status)
	assert.Equal(t, StatusSkipped, results[2].Status)
}

func TestOutcomeErr(t *testing.T) {
	ok := NewOutcome(Plan{}, false, []Result{{ID: "a", Status: StatusDone}})
	assert.NoError(t, ok.Err())

	mixed := NewOutcome(Plan{}, false, []Result{
		{ID: "a", Status: StatusFailed, err: errors.New("boom")},
		{ID: "b", Status: StatusFailed, err: fs.ErrPermission},
	})
	assert.Equal(t, apperr.CodeInternal, apperr.CodeOf(mixed.Err()))

	empty := NewOutcome(Plan{}, true, nil)
	assert.NotNil(t, empty.Results, "results encode as [] not null")
}

// recordingPrompter remembers what Select was offered.
type recordingPrompter struct {
	fakePrompter
	offered []Action
	usedSel bool
}

func (r *recordingPrompter) Select(ctx context.Context, title string, acts []Action) ([]string, error) {
	r.usedSel = true
	r.offered = acts
	return r.fakePrompter.Select(ctx, title, acts)
}

func optInPlan() Plan {
	return Plan{Tool: "clean", Actions: []Action{
		{ID: "clean.packages", Bytes: 10},
		{ID: "clean.packages.meta.linux-generic", Bytes: 5, OptIn: true},
	}}
}

// Opt-in actions never run by default: not with --yes, not after a yes/no
// prompt, and not in the estimated total.
func TestOptInActionsNeedAnExplicitPick(t *testing.T) {
	ctx := context.Background()
	assert.Equal(t, int64(10), optInPlan().TotalBytes())

	d, acts, err := Decide(ctx, optInPlan(), Options{Yes: true})
	require.NoError(t, err)
	assert.Equal(t, Proceed, d)
	assert.Equal(t, []string{"clean.packages"}, ids(acts), "--yes skips opt-in actions")

	only := Plan{Tool: "clean", Actions: []Action{{ID: "clean.meta", OptIn: true}}}
	d, acts, err = Decide(ctx, only, Options{Yes: true})
	require.NoError(t, err)
	assert.Equal(t, NothingToDo, d)
	assert.Empty(t, acts)
	d, _, err = Decide(ctx, only, Options{})
	require.NoError(t, err, "non-interactive: nothing would run, so nothing to confirm")
	assert.Equal(t, NothingToDo, d)

	// Interactive without multi-select still uses the picker when an
	// opt-in action is present; picking it runs it.
	pr := &recordingPrompter{fakePrompter: fakePrompter{selected: []string{"clean.packages", "clean.packages.meta.linux-generic"}}}
	_, acts, err = Decide(ctx, optInPlan(), Options{Interactive: true, Prompter: pr})
	require.NoError(t, err)
	assert.True(t, pr.usedSel)
	assert.Len(t, pr.offered, 2)
	assert.Equal(t, []string{"clean.packages", "clean.packages.meta.linux-generic"}, ids(acts))

	// Keeping the defaults leaves the opt-in action out.
	pr = &recordingPrompter{fakePrompter: fakePrompter{selected: []string{"clean.packages"}}}
	_, acts, err = Decide(ctx, optInPlan(), Options{Interactive: true, MultiSelect: true, Prompter: pr})
	require.NoError(t, err)
	assert.Equal(t, []string{"clean.packages"}, ids(acts))
}

func ids(acts []Action) []string {
	out := []string{}
	for _, a := range acts {
		out = append(out, a.ID)
	}
	return out
}
