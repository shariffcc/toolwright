package repos

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/platform"
)

// A git hook exports GIT_DIR and friends for its own repository. Inherited,
// every repo tw reads would resolve to that one: scan, pull and prune all
// go through git(), which removes them.
func TestGitIgnoresInheritedRepoLocation(t *testing.T) {
	f := newFixture(t)
	a := f.clone(t, "a") // in sync with origin, no other branch
	b := filepath.Join(f.root, "b")
	gitRun(t, f.root, "-c", "init.defaultBranch=main", "init", "-q", b)
	commitFile(t, b, "b.txt", "b")
	gitRun(t, b, "checkout", "-q", "-b", "merged-in-b")
	commitFile(t, b, "m.txt", "m")
	gitRun(t, b, "checkout", "-q", "main")
	gitRun(t, b, "merge", "-q", "--no-ff", "-m", "merge", "merged-in-b")

	// What a hook running in repo a would export.
	t.Setenv("GIT_DIR", filepath.Join(a, ".git"))
	t.Setenv("GIT_WORK_TREE", a)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(a, ".git", "index"))
	t.Setenv("GIT_COMMON_DIR", filepath.Join(a, ".git"))
	t.Setenv("GIT_OBJECT_DIRECTORY", filepath.Join(a, ".git", "objects"))

	rep, err := Scan(context.Background(), realDeps(), Options{Roots: []string{f.root}})
	require.NoError(t, err)
	m := byName(rep.Repos)
	assert.Equal(t, "origin/main", m["a"].Upstream)
	assert.Empty(t, m["b"].Upstream, "b has no remote")
	assert.NotEqual(t, m["a"].Head, m["b"].Head)

	pp, err := PlanPrune(context.Background(), Deps{FS: platform.OSFS{}, Runner: platform.ExecRunner{}}, PruneOptions{Roots: []string{f.root}})
	require.NoError(t, err)
	require.Len(t, pp.Plan.Actions, 1)
	assert.Equal(t, b+":merged-in-b", pp.Plan.Actions[0].Target)
}
