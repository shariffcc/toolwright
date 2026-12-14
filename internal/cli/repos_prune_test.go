package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/testutil"
	"github.com/shariffcc/toolwright/internal/tools/repos"
)

func reposPruneSamplePlan() confirm.Plan {
	return confirm.Plan{Tool: "repos", Summary: "delete 2 merged branch(es) in 2 repo(s)", Actions: []confirm.Action{
		{ID: "repos.prune.home-you-work-api-fix-login", Kind: confirm.KindExec, Target: "/home/you/work/api:fix/login",
			Description: "git branch -d fix/login in api (merged into origin/main)"},
		{ID: "repos.prune.home-you-work-api-spike", Kind: confirm.KindExec, Target: "/home/you/work/api:spike",
			Description: "branch spike in api (upstream gone, not merged into origin/main)", Blocked: repos.PruneNotMerged},
		{ID: "repos.prune.home-you-work-web-old-nav", Kind: confirm.KindExec, Target: "/home/you/work/web:old-nav",
			Description: "git branch -d old-nav in web (merged into master)"},
		{ID: "repos.prune.home-you-work-web-develop", Kind: confirm.KindExec, Target: "/home/you/work/web:develop",
			Description: "git branch -d develop in web (merged into master)", Blocked: repos.PruneProtected},
	}}
}

func TestRenderReposPruneGolden(t *testing.T) {
	r, buf := plainRenderer()
	renderPlan(r, reposPruneSamplePlan())
	testutil.Golden(t, "repos_prune_plain", buf.Bytes())

	var js bytes.Buffer
	require.NoError(t, output.WriteJSON(&js, output.NewEnvelope("repos", "dev", confirm.NewOutcome(reposPruneSamplePlan(), true, nil), nil, nil)))
	testutil.Golden(t, "repos_prune_json", js.Bytes())
}

func reposPruneGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	require.NoError(t, err, string(out))
	return strings.TrimSpace(string(out))
}

// End to end through the CLI: a merged branch, a protected one (from the
// config), the current one and unmerged work. --dry-run changes nothing;
// --yes deletes only the merged branch.
func TestReposPruneDryRunThenYes(t *testing.T) {
	cfgPath := isolate(t)
	require.NoError(t, os.MkdirAll(filepath.Dir(cfgPath), 0o750))
	require.NoError(t, os.WriteFile(cfgPath, []byte("[repos]\nprotected_branches = [\"keep\"]\n"), 0o600))

	root := t.TempDir()
	dir := filepath.Join(root, "app")
	gitRepo(t, dir) // isolates git config; one commit on main
	// Each merged branch has a commit of its own, merged with a merge commit.
	for _, br := range []string{"merged", "keep", "here"} {
		reposPruneGit(t, dir, "checkout", "-q", "-b", br, "main")
		reposPruneGit(t, dir, "commit", "-q", "--allow-empty", "-m", br)
		reposPruneGit(t, dir, "checkout", "-q", "main")
		reposPruneGit(t, dir, "merge", "-q", "--no-ff", "-m", "merge "+br, br)
	}
	reposPruneGit(t, dir, "branch", "fresh") // no commits of its own
	reposPruneGit(t, dir, "checkout", "-q", "-b", "wip")
	reposPruneGit(t, dir, "commit", "-q", "--allow-empty", "-m", "wip")
	reposPruneGit(t, dir, "checkout", "-q", "here")
	list := func() string { return reposPruneGit(t, dir, "branch", "--format=%(refname:short)") }
	before := list()

	code, out, errOut := run(t, "repos", "prune", root, "--dry-run", "--json")
	require.Equal(t, apperr.ExitOK, code, out+errOut)
	var env struct {
		Tool string          `json:"tool"`
		Data confirm.Outcome `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	assert.Equal(t, "repos", env.Tool)
	assert.True(t, env.Data.DryRun)
	blocked := map[string]string{}
	for _, a := range env.Data.Plan.Actions {
		blocked[a.Target] = a.Blocked
	}
	assert.Equal(t, map[string]string{
		dir + ":merged": "",
		dir + ":keep":   repos.PruneProtected,
		dir + ":here":   repos.PruneCurrent,
	}, blocked, "main is the default, wip is unmerged and fresh has no commits: none is in the plan")
	assert.Equal(t, before, list(), "--dry-run deletes nothing")

	code, out, errOut = run(t, "repos", "prune", root, "--yes", "--json")
	require.Equal(t, apperr.ExitOK, code, out+errOut)
	assert.Equal(t, "fresh\nhere\nkeep\nmain\nwip", list())
}

func TestReposPruneNoRepos(t *testing.T) {
	isolate(t)
	code, out, errOut := run(t, "repos", "prune", t.TempDir(), "--yes")
	require.Equal(t, apperr.ExitOK, code, out+errOut)
	assert.Contains(t, errOut, "no git repositories found")
}
