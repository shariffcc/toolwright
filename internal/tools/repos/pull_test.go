package repos

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/platform/platformtest"
)

func TestPlanPullBlockedReasons(t *testing.T) {
	repos := []Repo{
		{Path: "/p/ok", Name: "ok", Branch: "main", Upstream: "origin/main", Behind: 2},
		{Path: "/p/current", Name: "current", Branch: "main", Upstream: "origin/main"},
		{Path: "/p/ahead", Name: "ahead", Branch: "main", Upstream: "origin/main", Ahead: 1},
		{Path: "/p/dirty", Name: "dirty", Branch: "main", Upstream: "origin/main", Dirty: 3, Behind: 1},
		{Path: "/p/detached", Name: "detached", Detached: true},
		{Path: "/p/local", Name: "local", Branch: "main"},
		{Path: "/p/gone", Name: "gone", Branch: "feat", Upstream: "origin/feat", UpstreamGone: true},
		{Path: "/p/diverged", Name: "diverged", Branch: "main", Upstream: "origin/main", Ahead: 1, Behind: 1},
		{Path: "/p/broken", Name: "broken", Error: "fatal: detected dubious ownership"},
	}
	plan := PlanPull(repos)
	require.NoError(t, plan.Validate())
	assert.Equal(t, "repos", plan.Tool)
	require.Len(t, plan.Actions, len(repos))

	blocked := map[string]string{}
	for _, a := range plan.Actions {
		assert.Equal(t, confirm.KindExec, a.Kind)
		blocked[a.Target] = a.Blocked
	}
	assert.Empty(t, blocked["/p/ok"])
	assert.Empty(t, blocked["/p/current"], "behind may be stale without --fetch; pull anyway")
	assert.Empty(t, blocked["/p/ahead"])
	assert.Contains(t, blocked["/p/dirty"], "uncommitted changes (3 files)")
	assert.Contains(t, blocked["/p/detached"], "detached HEAD")
	assert.Contains(t, blocked["/p/local"], "no upstream")
	assert.Contains(t, blocked["/p/gone"], "no longer exists")
	assert.Contains(t, blocked["/p/diverged"], "diverged")
	assert.Contains(t, blocked["/p/broken"], "dubious ownership")

	assert.Equal(t, "repos.pull.p-ok", plan.Actions[0].ID)
	assert.Contains(t, plan.Actions[0].Description, "(2 behind)")
	assert.Equal(t, "fast-forward 3 of 9 repo(s)", plan.Summary)
}

func TestPlanPullUniqueIDs(t *testing.T) {
	plan := PlanPull([]Repo{
		{Path: "/a/b c", Upstream: "o/m"},
		{Path: "/a/b-c", Upstream: "o/m"},
	})
	require.NoError(t, plan.Validate())
	assert.NotEqual(t, plan.Actions[0].ID, plan.Actions[1].ID)
}

// refs snapshots HEAD and every ref of a repo.
func refs(t *testing.T, dir string) string {
	t.Helper()
	return gitRun(t, dir, "rev-parse", "HEAD") + "\n" + gitRun(t, dir, "for-each-ref")
}

func actionFor(t *testing.T, plan confirm.Plan, path string) confirm.Action {
	t.Helper()
	for _, a := range plan.Actions {
		if a.Target == path {
			return a
		}
	}
	t.Fatalf("no action for %s", path)
	return confirm.Action{}
}

// TestPullDryRunChangesNothing is the dry-run guarantee: scanning, planning
// and deciding with --dry-run never runs `git pull` and leaves every repo's
// HEAD and refs exactly as they were.
func TestPullDryRunChangesNothing(t *testing.T) {
	f := newFixture(t)
	paths := standardRepos(t, f)
	before := map[string]string{}
	for name, p := range paths {
		if name != "empty" { // no HEAD to snapshot
			before[name] = refs(t, p)
		}
	}

	rec := &recordingRunner{Runner: platform.ExecRunner{}}
	rep, err := Scan(context.Background(), Deps{FS: platform.OSFS{}, Runner: rec}, Options{Roots: []string{f.root}})
	require.NoError(t, err)
	plan := PlanPull(rep.Repos)
	assert.Empty(t, actionFor(t, plan, paths["behind"]).Blocked, "the behind repo is pullable")

	decision, chosen, err := confirm.Decide(context.Background(), plan, confirm.Options{DryRun: true})
	require.NoError(t, err)
	assert.Equal(t, confirm.DryRun, decision)
	assert.Empty(t, chosen)

	assert.False(t, rec.ran("pull"), "dry run must not pull")
	assert.False(t, rec.ran("fetch"), "dry run must not fetch")
	for name, want := range before {
		assert.Equal(t, want, refs(t, paths[name]), "%s changed during a dry run", name)
	}
}

func TestPullExecutorFastForwards(t *testing.T) {
	f := newFixture(t)
	paths := standardRepos(t, f)
	remoteTip := gitRun(t, f.remote, "rev-parse", "main")
	require.NotEqual(t, remoteTip, gitRun(t, paths["behind"], "rev-parse", "HEAD"))
	divergedBefore := refs(t, paths["diverged"])

	rep, err := Scan(context.Background(), realDeps(), Options{Roots: []string{f.root}})
	require.NoError(t, err)
	plan := PlanPull(rep.Repos)
	results := confirm.Execute(context.Background(), plan.Actions, PullExecutor(platform.ExecRunner{}), nil)

	status := map[string]confirm.Status{}
	errs := map[string]string{}
	for i, r := range results {
		status[plan.Actions[i].Target] = r.Status
		errs[plan.Actions[i].Target] = r.Error
	}
	assert.Equal(t, confirm.StatusDone, status[paths["behind"]])
	assert.Equal(t, confirm.StatusDone, status[paths["clean"]], "stale view, but pull fetches")
	assert.Equal(t, confirm.StatusSkipped, status[paths["dirty"]])
	assert.Equal(t, confirm.StatusSkipped, status[paths["diverged"]])
	// "ahead" looked pullable offline, but pull's own fetch reveals that the
	// remote moved too: --ff-only refuses and the error says why.
	assert.Equal(t, confirm.StatusFailed, status[paths["ahead"]])
	assert.Contains(t, errs[paths["ahead"]], "fast-forward")

	assert.Equal(t, remoteTip, gitRun(t, paths["behind"], "rev-parse", "HEAD"))
	assert.Equal(t, remoteTip, gitRun(t, paths["clean"], "rev-parse", "HEAD"))
	assert.Equal(t, divergedBefore, refs(t, paths["diverged"]), "blocked repo untouched")
}

func TestPullExecutorRechecksBeforePulling(t *testing.T) {
	f := newFixture(t)
	dir := f.clone(t, "repo")
	f.push(t)
	gitRun(t, dir, "fetch", "-q")
	plan := PlanPull([]Repo{Inspect(context.Background(), platform.ExecRunner{}, dir)})
	require.Empty(t, plan.Actions[0].Blocked)

	// The user starts editing between the preview and the confirmation.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "README"), []byte("edit\n"), 0o600))
	before := refs(t, dir)

	err := PullExecutor(platform.ExecRunner{})(context.Background(), plan.Actions[0])
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not pulled: uncommitted changes")
	assert.Equal(t, before, refs(t, dir))
}

// TestPullIgnoresPullRebaseConfig: a repo-local pull.rebase=true must not
// make the executor rebase local commits onto a moved remote.
func TestPullIgnoresPullRebaseConfig(t *testing.T) {
	f := newFixture(t)
	dir := f.clone(t, "repo")
	commitFile(t, dir, "local.txt", "mine")
	f.push(t)
	gitRun(t, dir, "config", "pull.rebase", "true")
	act := PlanPull([]Repo{Inspect(context.Background(), platform.ExecRunner{}, dir)}).Actions[0]
	require.Empty(t, act.Blocked, "offline it only looks ahead")
	before := gitRun(t, dir, "rev-parse", "HEAD")

	err := PullExecutor(platform.ExecRunner{})(context.Background(), act)
	require.ErrorContains(t, err, "fast-forward")
	assert.Equal(t, before, gitRun(t, dir, "rev-parse", "HEAD"), "local commit not rewritten")
}

// fakeClean returns canned output describing a clean repo with an upstream.
func fakeClean(path, statusExtra string) map[string]platformtest.Response {
	g := "git -c core.fsmonitor=false -C " + path + " "
	return map[string]platformtest.Response{
		g + "status --porcelain=v2 --branch": {Stdout: "# branch.oid abc\n# branch.head main\n" +
			"# branch.upstream origin/main\n# branch.ab +0 -2\n" + statusExtra},
		g + "stash list":                         {},
		g + "log -1 --format=%ct":                {Stdout: "1700000000\n"},
		g + "pull --ff-only --no-rebase --quiet": {ExitCode: 1, Stderr: "hint: no\nfatal: Not possible to fast-forward, aborting.\n"},
	}
}

func TestPullDryRunWithFakeRunner(t *testing.T) {
	fake := &platformtest.FakeRunner{Responses: fakeClean("/p/repo", "")}
	r := Inspect(context.Background(), fake, "/p/repo")
	require.Empty(t, r.Error)
	assert.Equal(t, 2, r.Behind)

	plan := PlanPull([]Repo{r})
	decision, _, err := confirm.Decide(context.Background(), plan, confirm.Options{DryRun: true})
	require.NoError(t, err)
	assert.Equal(t, confirm.DryRun, decision)
	for _, c := range fake.Calls() {
		assert.NotContains(t, c, "pull", "planning must not pull")
	}
}

func TestPullExecutorReportsGitError(t *testing.T) {
	fake := &platformtest.FakeRunner{Responses: fakeClean("/p/repo", "")}
	act := PlanPull([]Repo{Inspect(context.Background(), fake, "/p/repo")}).Actions[0]

	err := PullExecutor(fake)(context.Background(), act)
	require.Error(t, err)
	assert.Equal(t, "git pull failed: fatal: Not possible to fast-forward, aborting.", err.Error())
}

func TestPullExecutorRefusesIfNowDirty(t *testing.T) {
	fake := &platformtest.FakeRunner{Responses: fakeClean("/p/repo", "1 .M N... 100644 100644 100644 a b f.go\n")}
	act := confirm.Action{ID: "repos.pull.p-repo", Kind: confirm.KindExec, Target: "/p/repo"}

	err := PullExecutor(fake)(context.Background(), act)
	require.ErrorContains(t, err, "not pulled: uncommitted changes")
	for _, c := range fake.Calls() {
		assert.NotContains(t, c, "pull")
	}
}

// git pull reaches the network: it runs detached from the terminal with
// askpass disabled, so ssh can't stop to ask anything.
func TestPullRunsDetached(t *testing.T) {
	fake := &platformtest.FakeRunner{Responses: fakeClean("/p/repo", "")}
	act := PlanPull([]Repo{Inspect(context.Background(), fake, "/p/repo")}).Actions[0]
	_ = PullExecutor(fake)(context.Background(), act)

	var pulled bool
	for _, c := range fake.Cmds() {
		if slices.Contains(c.Args, "pull") {
			pulled = true
			assert.True(t, c.Detach)
			assert.Contains(t, c.Env, "GIT_ASKPASS=")
			assert.Contains(t, c.Env, "GIT_TERMINAL_PROMPT=0")
		} else {
			assert.False(t, c.Detach, "local git commands need no detaching: %s", c)
		}
	}
	assert.True(t, pulled)
}
