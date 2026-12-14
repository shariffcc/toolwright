package repos

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/platform"
)

// pruneRepo clones the fixture's remote (so origin/HEAD is origin/main) and
// makes one branch per case. Each merged branch has a commit of its own,
// and main moves on after the merges (see TestPruneSkipsBranchesWithoutCommits).
//
//	done      a commit merged into origin/main       → deleted
//	gone-done upstream deleted, merged                → deleted
//	develop   merged, but protected                   → blocked
//	feat/x    merged, and checked out (current)       → blocked
//	gone-wip  upstream deleted, not merged            → blocked "not merged"
//	wip       not merged, no upstream                 → left out
//	fresh     no commits of its own (at main's tip)   → left out
//	main      the default branch                      → left out
func pruneRepo(t *testing.T, f fixture) string {
	t.Helper()
	dir := f.clone(t, "app")

	// done → gone-done → develop → feat/x, each one commit on the previous,
	// each pushed to origin/main ("merged" upstream).
	for _, b := range []string{"done", "gone-done", "develop", "feat/x"} {
		gitRun(t, dir, "checkout", "-q", "-b", b)
		commitFile(t, dir, strings.ReplaceAll(b, "/", "-")+".txt", b)
		gitRun(t, dir, "push", "-q", "origin", b+":main")
	}
	gitRun(t, dir, "checkout", "-q", "gone-done")
	gitRun(t, dir, "push", "-q", "-u", "origin", "gone-done")
	gitRun(t, dir, "push", "-q", "origin", "--delete", "gone-done")

	// main catches up, then moves on.
	gitRun(t, dir, "checkout", "-q", "main")
	gitRun(t, dir, "merge", "-q", "--ff-only", "origin/main")
	commitFile(t, dir, "later.txt", "later")
	gitRun(t, dir, "push", "-q", "origin", "main")

	gitRun(t, dir, "checkout", "-q", "-b", "gone-wip")
	commitFile(t, dir, "gone-wip.txt", "wip")
	gitRun(t, dir, "push", "-q", "-u", "origin", "gone-wip")
	gitRun(t, dir, "push", "-q", "origin", "--delete", "gone-wip")

	gitRun(t, dir, "checkout", "-q", "-b", "wip", "main")
	commitFile(t, dir, "wip.txt", "wip")

	gitRun(t, dir, "branch", "fresh", "main")
	gitRun(t, dir, "checkout", "-q", "feat/x")
	return dir
}

func branches(t *testing.T, dir string) string {
	t.Helper()
	return gitRun(t, dir, "branch", "--format=%(refname:short)")
}

func planPrune(t *testing.T, root string, runner platform.Runner) (confirm.Plan, confirm.Executor, []string) {
	t.Helper()
	pp, err := PlanPrune(context.Background(), Deps{FS: platform.OSFS{}, Runner: runner},
		PruneOptions{Roots: []string{root}, Protected: []string{"main", "master", "develop", "trunk"}})
	require.NoError(t, err)
	require.NoError(t, pp.Plan.Validate())
	return pp.Plan, pp.Run, pp.Warnings
}

// byBranch maps "branch" to its action, for one-repo plans.
func byBranch(plan confirm.Plan) map[string]confirm.Action {
	m := map[string]confirm.Action{}
	for _, a := range plan.Actions {
		m[a.Target[strings.LastIndexByte(a.Target, ':')+1:]] = a
	}
	return m
}

func TestPrunePlan(t *testing.T) {
	f := newFixture(t)
	dir := pruneRepo(t, f)
	plan, _, warnings := planPrune(t, f.root, platform.ExecRunner{})
	assert.Empty(t, warnings)
	assert.Equal(t, "repos", plan.Tool)

	acts := byBranch(plan)
	require.Len(t, acts, 5, "main, wip and fresh are not in the plan: %v", acts)
	assert.NotContains(t, acts, "main")
	assert.NotContains(t, acts, "wip", "unmerged work in progress is left alone")
	assert.NotContains(t, acts, "fresh", "no commits of its own")

	for _, b := range []string{"done", "gone-done"} {
		assert.Empty(t, acts[b].Blocked, b)
		assert.Equal(t, confirm.KindExec, acts[b].Kind)
		assert.Contains(t, acts[b].Description, "merged into origin/main", "origin/HEAD is the default")
	}
	assert.Equal(t, PruneNotMerged, acts["gone-wip"].Blocked)
	assert.Equal(t, PruneProtected, acts["develop"].Blocked)
	assert.Equal(t, PruneCurrent, acts["feat/x"].Blocked)

	assert.Equal(t, dir+":done", acts["done"].Target)
	assert.Equal(t, confirm.ID("repos", "prune", dir+":done"), acts["done"].ID)
	assert.Equal(t, "delete 2 merged branch(es) in 1 repo(s)", plan.Summary)
}

// TestPruneDryRunDeletesNothing is the dry-run guarantee: the branch list
// is identical before and after, and no `git branch -d` ever ran.
func TestPruneDryRunDeletesNothing(t *testing.T) {
	f := newFixture(t)
	dir := pruneRepo(t, f)
	before := branches(t, dir)
	rec := &recordingRunner{Runner: platform.ExecRunner{}}

	plan, run, _ := planPrune(t, f.root, rec)
	decision, chosen, err := confirm.Decide(context.Background(), plan, confirm.Options{DryRun: true, Yes: true})
	require.NoError(t, err)
	assert.Equal(t, confirm.DryRun, decision)
	assert.Empty(t, chosen)
	_ = run // never called on the dry-run path

	assert.Equal(t, before, branches(t, dir))
	for _, c := range rec.calls {
		assert.NotContains(t, c, " branch ", "planning never deletes: %s", c)
		assert.Contains(t, c, "-c core.fsmonitor=false", c)
	}
	assert.False(t, rec.ran("fetch"), "offline unless --fetch")
}

func TestPruneDeletesMergedOnly(t *testing.T) {
	f := newFixture(t)
	dir := pruneRepo(t, f)
	rec := &recordingRunner{Runner: platform.ExecRunner{}}
	plan, run, _ := planPrune(t, f.root, rec)

	decision, chosen, err := confirm.Decide(context.Background(), plan, confirm.Options{Yes: true})
	require.NoError(t, err)
	require.Equal(t, confirm.Proceed, decision)
	results := confirm.Execute(context.Background(), chosen, run, nil)
	require.Len(t, results, 2)
	for _, r := range results {
		assert.Equal(t, confirm.StatusDone, r.Status, r.Error)
	}

	assert.Equal(t, "develop\nfeat/x\nfresh\ngone-wip\nmain\nwip", branches(t, dir))
	// Remote branches are never touched; -D is never used.
	assert.Equal(t, "main", gitRun(t, f.remote, "branch", "--format=%(refname:short)"))
	for _, c := range rec.calls {
		assert.NotContains(t, c, " -D", c)
		assert.NotContains(t, c, "push", c)
	}
}

func TestPruneExecutorRechecks(t *testing.T) {
	f := newFixture(t)
	dir := pruneRepo(t, f)
	plan, run, _ := planPrune(t, f.root, platform.ExecRunner{})
	acts := byBranch(plan)

	// After the plan: "done" gets a new commit (no longer merged), and
	// "gone-done" becomes the current branch.
	gitRun(t, dir, "checkout", "-q", "done")
	commitFile(t, dir, "more.txt", "more")
	gitRun(t, dir, "checkout", "-q", "gone-done")

	err := run(context.Background(), acts["done"])
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no longer a merged branch")

	err = run(context.Background(), acts["gone-done"])
	require.Error(t, err)
	assert.Contains(t, err.Error(), "current branch")

	assert.Contains(t, branches(t, dir), "done")
	assert.Contains(t, branches(t, dir), "gone-done")
}

// origin/HEAD decides the default branch, even when it is not main.
func TestPruneUsesOriginHEAD(t *testing.T) {
	f := newFixture(t)
	dir := f.clone(t, "app")
	gitRun(t, dir, "checkout", "-q", "-b", "fix")
	commitFile(t, dir, "f.txt", "f")
	gitRun(t, dir, "push", "-q", "origin", "fix:release")
	// release moves on past fix.
	gitRun(t, dir, "checkout", "-q", "--detach", "fix")
	commitFile(t, dir, "r.txt", "r")
	gitRun(t, dir, "push", "-q", "origin", "HEAD:release")
	gitRun(t, dir, "fetch", "-q")
	gitRun(t, dir, "remote", "set-head", "origin", "release")
	gitRun(t, dir, "checkout", "-q", "main")

	plan, _, warnings := planPrune(t, f.root, platform.ExecRunner{})
	assert.Empty(t, warnings)
	acts := byBranch(plan)
	assert.NotContains(t, acts, "release", "the default branch itself")
	require.Contains(t, acts, "fix")
	assert.Empty(t, acts["fix"].Blocked)
	assert.Contains(t, acts["fix"].Description, "merged into origin/release")
	assert.Equal(t, PruneCurrent, acts["main"].Blocked, "main is merged into release, but checked out")
}

// Without a remote, a local main or master is the default branch; with
// neither, the repo is skipped with a warning.
func TestPruneLocalFallbacks(t *testing.T) {
	gitTest(t)
	root := t.TempDir()
	master := filepath.Join(root, "old")
	gitRun(t, root, "-c", "init.defaultBranch=master", "init", "-q", master)
	commitFile(t, master, "a.txt", "a")
	gitRun(t, master, "checkout", "-q", "-b", "topic")
	commitFile(t, master, "t.txt", "t")
	gitRun(t, master, "checkout", "-q", "master")
	gitRun(t, master, "merge", "-q", "--no-ff", "-m", "merge topic", "topic")

	odd := filepath.Join(root, "odd")
	gitRun(t, root, "-c", "init.defaultBranch=trunk2", "init", "-q", odd)
	commitFile(t, odd, "a.txt", "a")

	empty := filepath.Join(root, "empty")
	gitRun(t, root, "init", "-q", empty)

	plan, _, warnings := planPrune(t, root, platform.ExecRunner{})
	require.Len(t, plan.Actions, 1)
	assert.Equal(t, master+":topic", plan.Actions[0].Target)
	assert.Contains(t, plan.Actions[0].Description, "merged into master")
	require.Len(t, warnings, 1, "the empty repo is skipped quietly")
	assert.Contains(t, warnings[0], odd+": no default branch")
}

func TestPruneUniqueIDs(t *testing.T) {
	gitTest(t)
	root := t.TempDir()
	dir := filepath.Join(root, "r")
	gitRun(t, root, "-c", "init.defaultBranch=main", "init", "-q", dir)
	commitFile(t, dir, "a.txt", "a")
	for _, br := range []string{"feat/a", "feat-a"} {
		gitRun(t, dir, "checkout", "-q", "-b", br, "main")
		commitFile(t, dir, strings.ReplaceAll(br, "/", "_")+".txt", br)
		gitRun(t, dir, "checkout", "-q", "main")
		gitRun(t, dir, "merge", "-q", "--no-ff", "-m", "merge", br)
	}

	plan, _, _ := planPrune(t, root, platform.ExecRunner{})
	require.Len(t, plan.Actions, 2)
	assert.NotEqual(t, plan.Actions[0].ID, plan.Actions[1].ID)
}

// A branch just created from main has no commits of its own: it is not
// merged work, so it is not offered for deletion, current or not.
func TestPruneSkipsBranchesWithoutCommits(t *testing.T) {
	gitTest(t)
	root := t.TempDir()
	dir := filepath.Join(root, "r")
	gitRun(t, root, "-c", "init.defaultBranch=main", "init", "-q", dir)
	commitFile(t, dir, "a.txt", "a")
	gitRun(t, dir, "branch", "new-idea")
	gitRun(t, dir, "checkout", "-q", "-b", "started")

	plan, _, warnings := planPrune(t, root, platform.ExecRunner{})
	assert.Empty(t, warnings)
	assert.Empty(t, plan.Actions)
}

// A merged branch checked out in another worktree is shown blocked with
// that worktree's path; git would refuse to delete it anyway.
func TestPruneBlocksWorktreeBranches(t *testing.T) {
	gitTest(t)
	root := t.TempDir()
	dir := filepath.Join(root, "r")
	gitRun(t, root, "-c", "init.defaultBranch=main", "init", "-q", dir)
	commitFile(t, dir, "a.txt", "a")
	for _, br := range []string{"in-wt", "plain"} {
		gitRun(t, dir, "checkout", "-q", "-b", br, "main")
		commitFile(t, dir, br+".txt", br)
		gitRun(t, dir, "checkout", "-q", "main")
		gitRun(t, dir, "merge", "-q", "--no-ff", "-m", "merge", br)
	}
	wt := filepath.Join(t.TempDir(), "wt") // outside root: Find must not see it
	gitRun(t, dir, "worktree", "add", "-q", wt, "in-wt")

	plan, run, _ := planPrune(t, root, platform.ExecRunner{})
	acts := byBranch(plan)
	require.Len(t, acts, 2)
	assert.Empty(t, acts["plain"].Blocked)
	assert.Equal(t, PruneWorktree+wt, acts["in-wt"].Blocked)

	results := confirm.Execute(context.Background(), plan.Runnable(), run, nil)
	require.Len(t, results, 1)
	assert.Equal(t, confirm.StatusDone, results[0].Status, results[0].Error)
	assert.Equal(t, "in-wt\nmain", branches(t, dir))
}

func TestParseWorktrees(t *testing.T) {
	out := "worktree /src/app\nHEAD 1111\nbranch refs/heads/main\n\n" +
		"worktree /src/app-wt\nHEAD 2222\nbranch refs/heads/feat/x\n\n" +
		"worktree /src/app-detached\nHEAD 3333\ndetached\n\n"
	assert.Equal(t, map[string]string{"main": "/src/app", "feat/x": "/src/app-wt"}, parseWorktrees(out))
}
