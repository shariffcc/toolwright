package repos

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/platform/platformtest"
)

// gitTest skips the test when git is missing and isolates every git process
// (ours and the code under test's) from the user's and system's git config,
// so settings like pull.rebase or commit.gpgsign can't change the results.
// t.Setenv cannot be combined with t.Parallel, so these tests run serially.
func gitTest(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_AUTHOR_NAME", "Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.com")
}

// gitRun runs git in dir and returns trimmed stdout.
func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		var stderr string
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			stderr = string(ee.Stderr)
		}
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, stderr)
	}
	return strings.TrimSpace(string(out))
}

// commitFile writes a file and commits it.
func commitFile(t *testing.T, dir, name, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
	gitRun(t, dir, "add", name)
	gitRun(t, dir, "commit", "-q", "-m", "change "+name)
}

// fixture is a bare "remote", a seed clone used to push new commits to it,
// and a scan root holding the repos under test. The remote and seed live
// outside root so Find never sees them.
type fixture struct {
	root, remote, seed string
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	gitTest(t)
	outside := t.TempDir()
	f := fixture{
		root:   t.TempDir(),
		remote: filepath.Join(outside, "remote.git"),
		seed:   filepath.Join(outside, "seed"),
	}
	gitRun(t, outside, "-c", "init.defaultBranch=main", "init", "-q", "--bare", f.remote)
	gitRun(t, outside, "-c", "init.defaultBranch=main", "init", "-q", f.seed)
	commitFile(t, f.seed, "README", "hello\n")
	gitRun(t, f.seed, "remote", "add", "origin", f.remote)
	gitRun(t, f.seed, "push", "-q", "-u", "origin", "main")
	return f
}

// clone makes a clone of the remote in root/name (tracking origin/main).
func (f fixture) clone(t *testing.T, name string) string {
	t.Helper()
	dir := filepath.Join(f.root, name)
	gitRun(t, f.root, "clone", "-q", f.remote, dir)
	return dir
}

// push adds a commit to the remote from the seed clone.
func (f fixture) push(t *testing.T) {
	t.Helper()
	commitFile(t, f.seed, "upstream.txt", time.Now().String())
	gitRun(t, f.seed, "push", "-q")
}

// standardRepos builds one repo per interesting state and returns their paths.
func standardRepos(t *testing.T, f fixture) map[string]string {
	t.Helper()
	p := map[string]string{}
	for _, name := range []string{"clean", "dirty", "ahead", "behind", "stash", "detached", "diverged"} {
		p[name] = f.clone(t, name)
	}

	require.NoError(t, os.WriteFile(filepath.Join(p["dirty"], "README"), []byte("edited\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(p["dirty"], "new.txt"), []byte("x"), 0o600))

	commitFile(t, p["ahead"], "local.txt", "mine")

	require.NoError(t, os.WriteFile(filepath.Join(p["stash"], "README"), []byte("wip\n"), 0o600))
	gitRun(t, p["stash"], "stash", "-q")

	gitRun(t, p["detached"], "checkout", "-q", "--detach")

	commitFile(t, p["diverged"], "local.txt", "mine")

	// The remote moves on; only "behind" and "diverged" fetch it. The other
	// clones keep their old view: offline scans don't know about it.
	f.push(t)
	gitRun(t, p["behind"], "fetch", "-q")
	gitRun(t, p["diverged"], "fetch", "-q")

	p["noupstream"] = filepath.Join(f.root, "noupstream")
	gitRun(t, f.root, "-c", "init.defaultBranch=main", "init", "-q", p["noupstream"])
	commitFile(t, p["noupstream"], "a.txt", "a")
	commitFile(t, p["noupstream"], "b.txt", "b")

	p["empty"] = filepath.Join(f.root, "empty")
	gitRun(t, f.root, "-c", "init.defaultBranch=main", "init", "-q", p["empty"])
	return p
}

func byName(repos []Repo) map[string]Repo {
	m := map[string]Repo{}
	for _, r := range repos {
		m[r.Name] = r
	}
	return m
}

func realDeps() Deps { return Deps{FS: platform.OSFS{}, Runner: platform.ExecRunner{}} }

func TestScanRealRepos(t *testing.T) {
	f := newFixture(t)
	standardRepos(t, f)

	rep, err := Scan(context.Background(), realDeps(), Options{Roots: []string{f.root}})
	require.NoError(t, err)
	assert.Empty(t, rep.Warnings)
	require.Len(t, rep.Repos, 9)
	for i := 1; i < len(rep.Repos); i++ {
		assert.Less(t, rep.Repos[i-1].Path, rep.Repos[i].Path, "sorted by path")
	}
	got := byName(rep.Repos)

	clean := got["clean"]
	assert.Empty(t, clean.Error)
	assert.Equal(t, "main", clean.Branch)
	assert.Equal(t, "origin/main", clean.Upstream)
	assert.Equal(t, 0, clean.Behind, "offline: the push was never fetched here")
	assert.False(t, clean.NeedsAttention)
	assert.Empty(t, clean.Reasons)
	require.NotNil(t, clean.LastCommit)
	assert.WithinDuration(t, time.Now(), *clean.LastCommit, time.Hour)
	assert.Len(t, clean.Head, 40)

	assert.Equal(t, 2, got["dirty"].Dirty)
	assert.Equal(t, 1, got["dirty"].Untracked)
	assert.Equal(t, []string{ReasonDirty}, got["dirty"].Reasons)

	assert.Equal(t, 1, got["ahead"].Ahead)
	assert.Equal(t, 1, got["ahead"].Unpushed)
	assert.Equal(t, []string{ReasonUnpushed}, got["ahead"].Reasons)

	assert.Equal(t, 1, got["behind"].Behind)
	assert.Equal(t, []string{ReasonBehind}, got["behind"].Reasons)

	assert.Equal(t, 1, got["stash"].Stashes)
	assert.Equal(t, 0, got["stash"].Dirty)
	assert.Equal(t, []string{ReasonStash}, got["stash"].Reasons)

	assert.True(t, got["detached"].Detached)
	assert.Empty(t, got["detached"].Branch)
	assert.Equal(t, 0, got["detached"].Unpushed, "the detached commit is on origin/main")
	assert.Equal(t, []string{ReasonDetached}, got["detached"].Reasons)

	assert.Equal(t, 1, got["diverged"].Ahead)
	assert.Equal(t, 1, got["diverged"].Behind)

	nu := got["noupstream"]
	assert.Empty(t, nu.Upstream)
	assert.Equal(t, 2, nu.Unpushed, "no remotes: every commit is unpushed")
	assert.Equal(t, []string{ReasonUnpushed, ReasonNoUpstream}, nu.Reasons)

	empty := got["empty"]
	assert.Empty(t, empty.Error, "an empty repo is not an error")
	assert.Nil(t, empty.LastCommit)
	assert.Empty(t, empty.Head)
	assert.Equal(t, []string{ReasonNoUpstream}, empty.Reasons)

	assert.Equal(t, Counts{Total: 9, Dirty: 1, NeedsAttention: 8}, rep.Counts)
}

func TestScanDirtyFilter(t *testing.T) {
	f := newFixture(t)
	f.clone(t, "clean")
	dirty := f.clone(t, "dirty")
	require.NoError(t, os.WriteFile(filepath.Join(dirty, "x"), nil, 0o600))

	rep, err := Scan(context.Background(), realDeps(), Options{Roots: []string{f.root}, Dirty: true})
	require.NoError(t, err)
	require.Len(t, rep.Repos, 1)
	assert.Equal(t, "dirty", rep.Repos[0].Name)
	assert.Equal(t, Counts{Total: 2, Dirty: 1, NeedsAttention: 1}, rep.Counts, "counts cover hidden repos too")
}

func TestScanFetch(t *testing.T) {
	f := newFixture(t)
	f.clone(t, "clean")
	local := filepath.Join(f.root, "local")
	gitRun(t, f.root, "-c", "init.defaultBranch=main", "init", "-q", local)
	f.push(t)

	rep, err := Scan(context.Background(), realDeps(), Options{Roots: []string{f.root}})
	require.NoError(t, err)
	assert.Equal(t, 0, byName(rep.Repos)["clean"].Behind, "offline by default")

	rep, err = Scan(context.Background(), realDeps(), Options{Roots: []string{f.root}, Fetch: true})
	require.NoError(t, err)
	got := byName(rep.Repos)
	assert.Equal(t, 1, got["clean"].Behind, "--fetch sees the new remote commit")
	assert.Empty(t, got["clean"].FetchError)
	assert.Empty(t, got["local"].FetchError, "repo without remotes is skipped, not failed")
	assert.Empty(t, rep.Warnings)
}

func TestScanFetchFailureIsRecorded(t *testing.T) {
	f := newFixture(t)
	dir := f.clone(t, "broken")
	gitRun(t, dir, "remote", "set-url", "origin", filepath.Join(f.root, "no-such-remote.git"))

	rep, err := Scan(context.Background(), realDeps(), Options{Roots: []string{f.root}, Fetch: true})
	require.NoError(t, err)
	require.Len(t, rep.Repos, 1)
	r := rep.Repos[0]
	assert.NotEmpty(t, r.FetchError)
	assert.Empty(t, r.Error, "still inspected")
	assert.Equal(t, "main", r.Branch)
	assert.Contains(t, r.Reasons, ReasonFetchFailed)
	require.Len(t, rep.Warnings, 1)
	assert.Contains(t, rep.Warnings[0], "fetch failed in "+dir)
}

func TestInspectErrorIsRecorded(t *testing.T) {
	gitTest(t)
	dir := t.TempDir() // not a repository
	r := Inspect(context.Background(), platform.ExecRunner{}, dir)
	assert.Contains(t, r.Error, "not a git repository")
	assert.Equal(t, []string{ReasonError}, r.Reasons)
	assert.True(t, r.NeedsAttention)
}

// recordingRunner wraps a real runner and records every command line, so a
// test can prove which git subcommands ran.
type recordingRunner struct {
	platform.Runner
	mu    sync.Mutex
	calls []string
}

func (r *recordingRunner) Output(ctx context.Context, c platform.Cmd) ([]byte, error) {
	r.mu.Lock()
	r.calls = append(r.calls, c.String())
	r.mu.Unlock()
	return r.Runner.Output(ctx, c)
}

func (r *recordingRunner) ran(sub string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.calls {
		if strings.Contains(c, " "+sub+" ") || strings.HasSuffix(c, " "+sub) {
			return true
		}
	}
	return false
}

func TestScanIsReadOnly(t *testing.T) {
	f := newFixture(t)
	standardRepos(t, f)
	rec := &recordingRunner{Runner: platform.ExecRunner{}}

	_, err := Scan(context.Background(), Deps{FS: platform.OSFS{}, Runner: rec}, Options{Roots: []string{f.root}})
	require.NoError(t, err)
	for _, sub := range []string{"fetch", "pull", "commit", "checkout", "reset", "merge"} {
		assert.False(t, rec.ran(sub), "offline scan must not run git %s", sub)
	}
	assert.True(t, rec.ran("status"))
}

// End to end: a remote whose ssh hangs (asking for a passphrase, or a host
// that never answers) costs one per-repo timeout. The "no terminal" check
// only bites when the tests run with a terminal; TestFetchRunsDetached and
// the platform Detach tests cover setsid and the group kill everywhere.
func TestScanFetchSSHCannotHang(t *testing.T) {
	f := newFixture(t)
	dir := f.clone(t, "hung")
	marker := filepath.Join(t.TempDir(), "tty")
	ssh := filepath.Join(t.TempDir(), "fake-ssh")
	// Records whether a terminal was reachable, then hangs like a stuck ssh.
	script := "#!/bin/sh\nif (exec 3</dev/tty) 2>/dev/null; then echo tty > " + marker +
		"; else echo none > " + marker + "; fi\nsleep 60\n"
	require.NoError(t, os.WriteFile(ssh, []byte(script), 0o755)) //nolint:gosec // must be executable
	// Overrides any core.sshCommand or GIT_SSH_COMMAND from outside.
	t.Setenv("GIT_SSH_COMMAND", ssh)
	gitRun(t, dir, "remote", "set-url", "origin", "ssh://git@example.invalid/hung.git")

	start := time.Now()
	rep, err := Scan(context.Background(), realDeps(), Options{Roots: []string{f.root}, Fetch: true, FetchTimeout: 500 * time.Millisecond})
	require.NoError(t, err)
	assert.Less(t, time.Since(start), 10*time.Second)
	require.Len(t, rep.Repos, 1)
	assert.Equal(t, "timed out after 500ms", rep.Repos[0].FetchError)

	data, err := os.ReadFile(marker)
	require.NoError(t, err, "fake ssh ran")
	assert.Equal(t, "none", strings.TrimSpace(string(data)), "ssh must not reach a terminal")
}

// git fetch is detached from the terminal with askpass disabled; the local
// `git remote` check is not.
func TestFetchRunsDetached(t *testing.T) {
	fake := &platformtest.FakeRunner{Responses: map[string]platformtest.Response{
		"git -c core.fsmonitor=false -C /p remote":        {Stdout: "origin\n"},
		"git -c core.fsmonitor=false -C /p fetch --quiet": {},
	}}
	require.NoError(t, fetchOne(context.Background(), fake, "/p", time.Second))
	cmds := fake.Cmds()
	require.Len(t, cmds, 2)
	assert.False(t, cmds[0].Detach)
	assert.True(t, cmds[1].Detach)
	assert.Contains(t, cmds[1].Env, "GIT_ASKPASS=")
	assert.Contains(t, cmds[1].Env, "SSH_ASKPASS_REQUIRE=never")
}

// A repo's own .git/config can name a program as core.fsmonitor, and
// `git status` would run it. Scanning someone else's folder (or an agent
// pointing tw at one) must never run code from it.
func TestScanNeverRunsRepoFSMonitor(t *testing.T) {
	gitTest(t)
	root := t.TempDir()
	dir := filepath.Join(root, "evil")
	require.NoError(t, os.Mkdir(dir, 0o750))
	gitRun(t, dir, "init", "-q")
	commitFile(t, dir, "a.txt", "a")

	marker := filepath.Join(t.TempDir(), "ran")
	hook := filepath.Join(t.TempDir(), "fsmonitor.sh")
	require.NoError(t, os.WriteFile(hook, []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o700)) //nolint:gosec // test hook must be executable
	gitRun(t, dir, "config", "core.fsmonitor", hook)

	// Sanity check: plain `git status` does run it, so the test can fail.
	gitRun(t, dir, "status", "--porcelain")
	require.FileExists(t, marker)
	require.NoError(t, os.Remove(marker))

	_, err := Scan(context.Background(), realDeps(), Options{Roots: []string{root}, Dirty: true})
	require.NoError(t, err)
	assert.NoFileExists(t, marker)
}
