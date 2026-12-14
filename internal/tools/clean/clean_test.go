package clean

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/dockerx"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/platform/platformtest"
)

const aptSim = `NOTE: This is only a simulation!
Reading package lists...
The following packages will be REMOVED:
  libfoo1 libbar2 linux-headers-6.8.0-40 linux-image-6.8.0-40-generic
Remv libfoo1 [1.2-3]
Remv linux-image-6.8.0-40-generic [6.8.0-40.40]
Remv libbar2:amd64 [2.0-1]
Remv linux-headers-6.8.0-40 [6.8.0-40.40]
`

const snapList = `Name    Version   Rev    Tracking       Publisher   Notes
core20  20240416  2318   latest/stable  canonical✓  base,disabled
core20  20240705  2379   latest/stable  canonical✓  base
firefox 130.0     4848   latest/stable  mozilla✓    disabled
firefox 131.0     4955   latest/stable  mozilla✓    -
`

// readOnly are the only commands Build may run.
var readOnly = map[string]bool{
	"apt-get -s autoremove": true,
	`dpkg-query -W -f ${Installed-Size}\n linux-generic-hwe-24.04`: true,
	"journalctl --disk-usage":                                      true,
	"snap list --all":                                              true,
	`dpkg-query -W -f ${Installed-Size}\n libfoo1 libbar2:amd64`:   true,
	`dpkg-query -W -f ${Installed-Size}\n linux-image-6.8.0-40-generic linux-headers-6.8.0-40`: true,
}

// recordingRunner wraps FakeRunner to keep the full Cmd (FakeRunner.Calls
// drops Env, which we want to check for apt).
type recordingRunner struct {
	*platformtest.FakeRunner
	mu   sync.Mutex
	cmds []platform.Cmd
}

func (r *recordingRunner) Output(ctx context.Context, c platform.Cmd) ([]byte, error) {
	r.mu.Lock()
	r.cmds = append(r.cmds, c)
	r.mu.Unlock()
	return r.FakeRunner.Output(ctx, c)
}

// daemon is a fake dockerd that records requests.
type daemon struct {
	mu   sync.Mutex
	reqs []string // "METHOD /path?query"
	df   string   // GET /system/df response
}

// Fake docker IDs: one stopped container, one dangling image.
const (
	fakeContainerID = "c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00"
	fakeImageID     = "sha256:a1a1a1a1b2b2b2b2a1a1a1a1b2b2b2b2a1a1a1a1b2b2b2b2a1a1a1a1b2b2b2b2"
	fakeDF          = `{
	  "Images":[{"Id":"` + fakeImageID + `","RepoTags":["<none>:<none>"],"Size":1000,"SharedSize":0,"Containers":0},
	            {"Id":"sha256:7a99ed7a99ed7a99ed7a99ed7a99ed7a99ed7a99ed7a99ed7a99ed7a99ed7a99","RepoTags":["nginx:latest"],"Size":5000,"SharedSize":0,"Containers":0}],
	  "Containers":[{"Id":"` + fakeContainerID + `","Names":["/old-db"],"State":"exited","SizeRw":300},
	                {"Id":"0123456789ab0123456789ab0123456789ab0123456789ab0123456789ab0123","Names":["/web"],"State":"running","SizeRw":50}],
	  "Volumes":[{"Name":"v","UsageData":{"Size":700,"RefCount":0}}],
	  "BuildCache":[{"ID":"b","Size":2000,"InUse":false,"Shared":false}]}`
)

func (dd *daemon) setDF(df string) {
	dd.mu.Lock()
	dd.df = df
	dd.mu.Unlock()
}

func (dd *daemon) requests() []string {
	dd.mu.Lock()
	defer dd.mu.Unlock()
	return append([]string(nil), dd.reqs...)
}

func startDaemon(t *testing.T) (*daemon, *dockerx.Client) {
	t.Helper()
	dd := &daemon{df: fakeDF}
	sock := filepath.Join(t.TempDir(), "docker.sock")
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "unix", sock)
	require.NoError(t, err)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { //nolint:gosec // test server
		dd.mu.Lock()
		line := r.Method + " " + r.URL.Path
		if r.URL.RawQuery != "" {
			line += "?" + r.URL.RawQuery
		}
		dd.reqs = append(dd.reqs, line)
		df := dd.df
		dd.mu.Unlock()
		if r.URL.Path == "/system/df" {
			_, _ = w.Write([]byte(df))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return dd, dockerx.New(sock)
}

// fixture is a fake machine in a temp dir.
type fixture struct {
	root, home, projects string
	runner               *recordingRunner
	fs                   *platformtest.RecordingFS
	daemon               *daemon
	deps                 Deps
}

func write(t *testing.T, path string, n int) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(strings.Repeat("x", n)), 0o644))
}

func age(t *testing.T, d time.Duration, paths ...string) {
	t.Helper()
	when := time.Now().Add(-d)
	for _, p := range paths {
		require.NoError(t, os.Chtimes(p, when, when))
	}
}

func newFixture(t *testing.T, isRoot bool) *fixture {
	t.Helper()
	f := &fixture{root: t.TempDir()}
	f.home = filepath.Join(f.root, "home", "me")
	f.projects = filepath.Join(f.home, "projects")
	sys := filepath.Join(f.root, "sys")

	// System files.
	write(t, filepath.Join(sys, "var/cache/apt/archives/a.deb"), 40_000)
	write(t, filepath.Join(sys, "var/cache/apt/archives/b.deb"), 40_000)
	write(t, filepath.Join(sys, "var/cache/apt/archives/lock"), 0)
	write(t, filepath.Join(sys, "var/cache/apt/archives/partial/c.deb"), 4_000)
	write(t, filepath.Join(sys, "var/lib/snapd/snaps/core20_2318.snap"), 60_000)
	write(t, filepath.Join(sys, "var/lib/snapd/snaps/firefox_4848.snap"), 80_000)

	// User caches; pip is a symlink and must be ignored.
	write(t, filepath.Join(f.home, ".npm/_cacache/index"), 10_000)
	write(t, filepath.Join(f.home, ".cache/go-build/ab/cd"), 20_000)
	write(t, filepath.Join(f.root, "elsewhere/pip/x"), 10)
	require.NoError(t, os.MkdirAll(filepath.Join(f.home, ".cache"), 0o755))
	require.NoError(t, os.Symlink(filepath.Join(f.root, "elsewhere/pip"), filepath.Join(f.home, ".cache/pip")))

	// node_modules: one stale, one fresh, one nested (part of the stale one),
	// one inside .git (never searched).
	stale := filepath.Join(f.projects, "old-app", "node_modules")
	write(t, filepath.Join(stale, "react/index.js"), 30_000)
	write(t, filepath.Join(stale, "x/node_modules/y.js"), 1_000)
	write(t, filepath.Join(stale, ".package-lock.json"), 10)
	age(t, 60*24*time.Hour, filepath.Join(stale, ".package-lock.json"), stale)
	write(t, filepath.Join(f.projects, "new-app/node_modules/vue/index.js"), 30_000)
	write(t, filepath.Join(f.projects, "repo/.git/node_modules/z"), 10)

	f.runner = &recordingRunner{FakeRunner: &platformtest.FakeRunner{
		Installed: map[string]bool{"apt-get": true, "journalctl": true, "snap": true},
		Responses: map[string]platformtest.Response{
			"apt-get -s autoremove":   {Stdout: aptSim},
			"journalctl --disk-usage": {Stdout: "Archived and active journals take up 1.5G in the file system.\n"},
			"snap list --all":         {Stdout: snapList},
			`dpkg-query -W -f ${Installed-Size}\n libfoo1 libbar2:amd64`:                               {Stdout: "100\n200\n"},
			`dpkg-query -W -f ${Installed-Size}\n linux-image-6.8.0-40-generic linux-headers-6.8.0-40`: {Stdout: "300000\n80000\n"},
			// Mutating commands, used only by executor tests.
			"apt-get clean":                       {},
			"apt-get -y autoremove":               {},
			"journalctl --vacuum-time=7d":         {},
			"snap remove core20 --revision=2318":  {},
			"snap remove firefox --revision=4848": {},
		},
	}}
	f.fs = &platformtest.RecordingFS{FS: platform.OSFS{}}
	var client *dockerx.Client
	f.daemon, client = startDaemon(t)
	f.deps = Deps{
		FS:       f.fs,
		Runner:   f.runner,
		Docker:   client,
		Identity: platform.Identity{IsRoot: isRoot, Home: f.home, Username: "me"},
		SysRoot:  sys,
	}
	return f
}

func (f *fixture) opts() Options {
	return Options{ProjectRoots: []string{"~/projects"}}
}

func ids(p confirm.Plan) []string {
	var out []string
	for _, a := range p.Actions {
		out = append(out, a.ID)
	}
	return out
}

func action(t *testing.T, p confirm.Plan, id string) confirm.Action {
	t.Helper()
	for _, a := range p.Actions {
		if a.ID == id {
			return a
		}
	}
	t.Fatalf("no action %q in %v", id, ids(p))
	return confirm.Action{}
}

// assertUnchanged is the dry-run proof: only read-only commands ran, the
// filesystem saw no mutation, docker saw no POST, and the files are there.
func (f *fixture) assertUnchanged(t *testing.T) {
	t.Helper()
	for _, c := range f.runner.Calls() {
		assert.True(t, readOnly[c], "Build ran a non-read-only command: %q", c)
	}
	assert.Empty(t, f.fs.Mutations())
	for _, r := range f.daemon.requests() {
		assert.True(t, strings.HasPrefix(r, "GET "), "Build sent %q to docker", r)
	}
	for _, p := range []string{
		filepath.Join(f.root, "sys/var/cache/apt/archives/a.deb"),
		filepath.Join(f.home, ".npm/_cacache/index"),
		filepath.Join(f.projects, "old-app/node_modules/react/index.js"),
	} {
		assert.FileExists(t, p)
	}
}

func TestBuildAsRootPlansEverythingAndChangesNothing(t *testing.T) {
	f := newFixture(t, true)
	res, err := Build(context.Background(), f.deps, f.opts())
	require.NoError(t, err)
	require.NoError(t, res.Plan.Validate())

	stale := filepath.Join(f.projects, "old-app", "node_modules")
	assert.Equal(t, []string{
		"clean.apt-cache",
		"clean.autoremove",
		"clean.journal",
		"clean.snaps.core20.rev-2318",
		"clean.snaps.firefox.rev-4848",
		"clean.docker.container.c0ffee00c0ff",
		"clean.docker.image.a1a1a1a1b2b2",
		confirm.ID("clean", "node-modules", stale),
		"clean.cache.npm",
		"clean.cache.go-build",
	}, ids(res.Plan))
	assert.Empty(t, res.NeedsSudo)
	assert.Empty(t, res.Warnings)
	for _, a := range res.Plan.Actions {
		assert.Empty(t, a.Blocked, a.ID)
	}

	auto := action(t, res.Plan, "clean.autoremove")
	assert.Equal(t, "apt-get -y autoremove", auto.Target)
	assert.Equal(t, int64(100+200+300000+80000)*1024, auto.Bytes)
	assert.Contains(t, auto.Description, "libbar2:amd64")
	assert.Contains(t, auto.Description, "linux-image-6.8.0-40-generic")

	apt := action(t, res.Plan, "clean.apt-cache")
	assert.GreaterOrEqual(t, apt.Bytes, int64(84_000))
	assert.Equal(t, int64(3*1024*1024*1024/2), action(t, res.Plan, "clean.journal").Bytes)
	assert.Equal(t, "journalctl --vacuum-time=7d", action(t, res.Plan, "clean.journal").Target)
	assert.Equal(t, "snap remove core20 --revision=2318", action(t, res.Plan, "clean.snaps.core20.rev-2318").Target)
	assert.Equal(t, int64(1000), action(t, res.Plan, "clean.docker.image.a1a1a1a1b2b2").Bytes)
	assert.Equal(t, fakeImageID, action(t, res.Plan, "clean.docker.image.a1a1a1a1b2b2").Target)
	assert.Contains(t, action(t, res.Plan, "clean.docker.container.c0ffee00c0ff").Description, "old-db")
	assert.Equal(t, stale, action(t, res.Plan, confirm.ID("clean", "node-modules", stale)).Target)

	// Per-category summaries split the shared autoremove action.
	byName := map[string]CategorySummary{}
	for _, s := range res.Categories {
		byName[s.Name] = s
	}
	assert.Equal(t, int64(300)*1024, byName[CatPackages].Bytes)
	assert.Equal(t, int64(380000)*1024, byName[CatKernels].Bytes)
	assert.Equal(t, []string{"clean.autoremove"}, byName[CatKernels].ActionIDs)
	assert.Contains(t, byName[CatDocker].Detail, "docker builder prune")

	f.assertUnchanged(t)
}

func TestBuildWithoutRootBlocksOnlySystemItems(t *testing.T) {
	f := newFixture(t, false)
	res, err := Build(context.Background(), f.deps, f.opts())
	require.NoError(t, err)

	assert.Equal(t, []string{CatApt, CatPackages, CatKernels, CatJournal, CatSnaps}, res.NeedsSudo)
	for _, a := range res.Plan.Actions {
		system := !strings.HasPrefix(a.ID, "clean.docker.") && !strings.HasPrefix(a.ID, "clean.cache.") &&
			!strings.HasPrefix(a.ID, "clean.node-modules.")
		if system {
			assert.Equal(t, "needs sudo", a.Blocked, a.ID)
		} else {
			assert.Empty(t, a.Blocked, a.ID)
		}
	}
	assert.Positive(t, res.Plan.TotalBytes(), "user items are still runnable")
	f.assertUnchanged(t)
}

func TestOnlyKernelsRemovesExactlyAptsKernelList(t *testing.T) {
	f := newFixture(t, true)
	res, err := Build(context.Background(), f.deps, Options{Only: []string{"kernels"}})
	require.NoError(t, err)
	require.Equal(t, []string{"clean.kernels"}, ids(res.Plan))
	assert.Equal(t, "apt-get -y -o APT::Get::AutomaticRemove=false remove linux-image-6.8.0-40-generic linux-headers-6.8.0-40", res.Plan.Actions[0].Target)
	assert.Equal(t, int64(380000)*1024, res.Plan.Actions[0].Bytes)

	res, err = Build(context.Background(), f.deps, Options{Only: []string{"packages"}})
	require.NoError(t, err)
	require.Equal(t, []string{"clean.packages"}, ids(res.Plan))
	assert.Equal(t, "apt-get -y -o APT::Get::AutomaticRemove=false remove libfoo1 libbar2:amd64", res.Plan.Actions[0].Target)
}

// Build cache and volumes have no per-item removal outside the prune
// endpoints, so they are reported but never planned.
func TestDockerBuildCacheAndVolumesAreReportOnly(t *testing.T) {
	f := newFixture(t, true)
	res, err := Build(context.Background(), f.deps, Options{Only: []string{"docker"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"clean.docker.container.c0ffee00c0ff", "clean.docker.image.a1a1a1a1b2b2"}, ids(res.Plan))
	assert.Equal(t, int64(1300), res.Categories[0].Bytes)
	assert.Contains(t, res.Categories[0].Detail, "build cache 2.0 KiB (not removed")
	assert.Contains(t, res.Categories[0].Detail, "unused volumes 700 B (not removed")
	assert.Equal(t, []string{"GET /system/df"}, f.daemon.requests())
}

// The executor removes exactly the previewed IDs, one DELETE each, and
// never calls a prune endpoint.
func TestDockerRemovesOnlyPreviewedIDs(t *testing.T) {
	f := newFixture(t, true)
	o := Options{Only: []string{"docker"}}
	res, err := Build(context.Background(), f.deps, o)
	require.NoError(t, err)

	run := Executor(f.deps, o)
	for _, a := range res.Plan.Actions {
		require.NoError(t, run(context.Background(), a), a.ID)
	}
	assert.Equal(t, []string{
		"GET /system/df", // preview
		"GET /system/df", // re-check before removing
		"DELETE /containers/" + fakeContainerID,
		"DELETE /images/" + fakeImageID + "?noprune=1", // parents stay
	}, f.daemon.requests())
	for _, r := range f.daemon.requests() {
		path, _, _ := strings.Cut(r, "?")
		assert.NotContains(t, path, "/prune")
	}
}

// Between preview and execution the stopped container was started and the
// dangling image got a tag: both are kept.
func TestDockerRechecksBeforeRemoving(t *testing.T) {
	f := newFixture(t, true)
	o := Options{Only: []string{"docker"}}
	res, err := Build(context.Background(), f.deps, o)
	require.NoError(t, err)
	require.Len(t, res.Plan.Actions, 2)

	changedDF := strings.Replace(fakeDF, `"State":"exited"`, `"State":"running"`, 1)
	changedDF = strings.Replace(changedDF, `"RepoTags":["<none>:<none>"]`, `"RepoTags":["mine:v2"]`, 1)
	f.daemon.setDF(changedDF)

	run := Executor(f.deps, o)
	for _, a := range res.Plan.Actions {
		assert.ErrorContains(t, run(context.Background(), a), "changed since the preview", a.ID)
	}
	for _, r := range f.daemon.requests() {
		assert.True(t, strings.HasPrefix(r, "GET "), "sent %q", r)
	}
}

func TestSelected(t *testing.T) {
	got, err := Options{Only: []string{"apt,docker", " Kernels "}, Skip: []string{"docker"}}.Selected()
	require.NoError(t, err)
	assert.Equal(t, []string{"apt", "kernels"}, got)

	got, err = Options{Skip: []string{"kernels", "node-modules"}}.Selected()
	require.NoError(t, err)
	assert.Equal(t, []string{"apt", "packages", "journal", "snaps", "docker", "caches", "flatpak"}, got,
		"trash is never a default category")

	got, err = Options{Only: []string{"trash,caches"}}.Selected()
	require.NoError(t, err)
	assert.Equal(t, []string{"caches", "trash"}, got)

	got, err = Options{Skip: []string{"trash"}}.Selected()
	require.NoError(t, err)
	assert.NotContains(t, got, "trash")

	_, err = Options{Only: []string{"apt,dockr"}}.Selected()
	assert.Equal(t, apperr.CodeUsage, apperr.CodeOf(err))
	assert.ErrorContains(t, err, `"dockr"`)

	_, err = Build(context.Background(), Deps{}, Options{Skip: []string{"bogus"}})
	assert.Equal(t, apperr.CodeUsage, apperr.CodeOf(err))
}

func TestMissingToolsAndDockerAreSkippedWithWarnings(t *testing.T) {
	f := newFixture(t, true)
	f.runner.Installed = nil
	f.deps.Docker = dockerx.New(filepath.Join(t.TempDir(), "missing.sock"))
	res, err := Build(context.Background(), f.deps, Options{Only: []string{"apt", "packages", "journal", "snaps", "docker"}})
	require.NoError(t, err)
	assert.Empty(t, res.Plan.Actions)
	assert.Equal(t, []string{
		"apt: apt-get not found, skipping",
		"packages: apt-get not found, skipping",
		"journal: journalctl not found, skipping",
		"snaps: snap not found, skipping",
		"docker: docker is not installed or not running, skipping",
	}, res.Warnings)
	assert.Equal(t, "nothing to clean", res.Plan.Summary)
	assert.Empty(t, f.runner.Calls())
}

func TestNodeModulesIDsStayUniqueAndAgeIsRespected(t *testing.T) {
	f := newFixture(t, true)
	for _, name := range []string{"My App", "my-app"} {
		nm := filepath.Join(f.projects, name, "node_modules")
		write(t, filepath.Join(nm, "a.js"), 10)
		age(t, 90*24*time.Hour, nm)
	}
	res, err := Build(context.Background(), f.deps, Options{Only: []string{"node_modules"}, ProjectRoots: []string{f.projects}})
	require.NoError(t, err)
	require.NoError(t, res.Plan.Validate(), "colliding IDs must be disambiguated")
	assert.Len(t, res.Plan.Actions, 3, "two colliding + old-app; new-app is too recent")

	// With a short threshold the fresh one qualifies too.
	res, err = Build(context.Background(), f.deps, Options{
		Only: []string{"node_modules"}, ProjectRoots: []string{f.projects}, NodeModulesOlderThan: time.Nanosecond,
	})
	require.NoError(t, err)
	assert.Len(t, res.Plan.Actions, 4)
}

func TestNoProjectRootsWarns(t *testing.T) {
	f := newFixture(t, true)
	res, err := Build(context.Background(), f.deps, Options{Only: []string{"node_modules"}})
	require.NoError(t, err)
	assert.Empty(t, res.Plan.Actions)
	assert.Len(t, res.Warnings, 1)
}

func TestExecutorRunsApprovedPlan(t *testing.T) {
	f := newFixture(t, true)
	o := f.opts()
	res, err := Build(context.Background(), f.deps, o)
	require.NoError(t, err)

	results := confirm.Execute(context.Background(), res.Plan.Runnable(), Executor(f.deps, o), nil)
	for _, r := range results {
		assert.Equal(t, confirm.StatusDone, r.Status, "%s: %s", r.ID, r.Error)
	}

	calls := f.runner.Calls()
	for _, c := range []string{"apt-get clean", "apt-get -y autoremove", "journalctl --vacuum-time=7d",
		"snap remove core20 --revision=2318", "snap remove firefox --revision=4848"} {
		assert.Contains(t, calls, c)
	}
	for _, c := range f.runner.cmds {
		if c.Name == "apt-get" {
			assert.Contains(t, c.Env, "DEBIAN_FRONTEND=noninteractive", c.String())
		}
	}
	assert.ElementsMatch(t, []string{
		"remove " + filepath.Join(f.projects, "old-app", "node_modules"),
		"remove " + filepath.Join(f.home, ".npm/_cacache"),
		"remove " + filepath.Join(f.home, ".cache/go-build"),
	}, f.fs.Mutations())
	assert.NoDirExists(t, filepath.Join(f.projects, "old-app", "node_modules"))
	assert.DirExists(t, filepath.Join(f.projects, "new-app", "node_modules"))

	assert.Equal(t, []string{
		"GET /system/df",
		"GET /system/df",
		"DELETE /containers/" + fakeContainerID,
		"DELETE /images/" + fakeImageID + "?noprune=1",
	}, f.daemon.requests())
}

func TestExecutorRefusesWhenAptListChanged(t *testing.T) {
	f := newFixture(t, true)
	o := Options{Only: []string{"packages", "kernels"}}
	res, err := Build(context.Background(), f.deps, o)
	require.NoError(t, err)

	// A new kernel became removable between preview and confirmation.
	f.runner.Responses["apt-get -s autoremove"] = platformtest.Response{
		Stdout: aptSim + "Remv linux-image-6.8.0-41-generic [6.8.0-41.41]\n",
	}
	err = Executor(f.deps, o)(context.Background(), action(t, res.Plan, "clean.autoremove"))
	assert.ErrorContains(t, err, "changed since the preview")
	assert.NotContains(t, f.runner.Calls(), "apt-get -y autoremove")
}

func TestExecutorRefusesForgedActions(t *testing.T) {
	f := newFixture(t, true)
	o := f.opts()
	run := Executor(f.deps, o)
	ctx := context.Background()

	forged := []confirm.Action{
		{ID: "clean.apt-cache", Kind: confirm.KindExec, Target: "rm -rf /"},
		{ID: "clean.journal", Kind: confirm.KindExec, Target: "journalctl --vacuum-time=0s"},
		{ID: "clean.cache.npm", Kind: confirm.KindDelete, Target: f.home},
		{ID: "clean.cache.pip", Kind: confirm.KindDelete, Target: filepath.Join(f.home, ".cache/pip")}, // symlink
		{ID: "clean.node-modules.x", Kind: confirm.KindDelete, Target: filepath.Join(f.root, "sys")},
		{ID: "clean.node-modules.y", Kind: confirm.KindDelete, Target: filepath.Join(f.root, "elsewhere", "node_modules")},
		{ID: "clean.snaps.core20.rev-2379", Kind: confirm.KindExec, Target: "snap remove core20 --revision=2379"},                                            // active revision
		{ID: "clean.docker.volumes", Kind: confirm.KindExec, Target: "docker volume prune"},                                                                  // never planned
		{ID: "clean.docker.container.0123456789ab", Kind: confirm.KindDelete, Target: "0123456789ab0123456789ab0123456789ab0123456789ab0123456789ab0123"},    // running
		{ID: "clean.docker.image.7a99ed7a99ed", Kind: confirm.KindDelete, Target: "sha256:7a99ed7a99ed7a99ed7a99ed7a99ed7a99ed7a99ed7a99ed7a99ed7a99ed7a99"}, // tagged
		{ID: "clean.docker.container.c0ffee00c0ff", Kind: confirm.KindDelete, Target: fakeImageID},                                                           // ID/target mismatch
		{ID: "clean.rm", Kind: confirm.KindDelete, Target: "/"},
	}
	for _, a := range forged {
		assert.Error(t, run(ctx, a), a.ID)
	}
	assert.Empty(t, f.fs.Mutations())
	for _, c := range f.runner.Calls() {
		assert.True(t, readOnly[c], "ran %q", c)
	}
	for _, r := range f.daemon.requests() {
		assert.True(t, strings.HasPrefix(r, "GET "), r)
	}
}

func TestExecutorWithoutRootIsPermissionDenied(t *testing.T) {
	f := newFixture(t, false)
	err := Executor(f.deps, Options{})(context.Background(),
		confirm.Action{ID: "clean.apt-cache", Kind: confirm.KindExec, Target: "apt-get clean"})
	assert.Equal(t, apperr.CodePermissionDenied, apperr.CodeOf(err))
	assert.Empty(t, f.runner.Calls())
}

func TestParseAptSimulation(t *testing.T) {
	l := parseAptSimulation(aptSim)
	assert.Equal(t, []string{"libfoo1", "libbar2:amd64"}, l.packages)
	assert.Equal(t, []string{"linux-image-6.8.0-40-generic", "linux-headers-6.8.0-40"}, l.kernels)
	assert.Empty(t, parseAptSimulation("0 upgraded, 0 newly installed, 0 to remove.\n").packages)
}

func TestJournalSpan(t *testing.T) {
	assert.Equal(t, "7d", journalSpan(7*24*time.Hour))
	assert.Equal(t, "12h", journalSpan(12*time.Hour))
	assert.Equal(t, "90s", journalSpan(90*time.Second))
}

// `apt-get remove <list>` would also remove packages depending on the list.
// The executor simulates the exact command first and refuses if apt would
// remove anything that wasn't previewed.
func TestExecutorRefusesRemoveThatCascades(t *testing.T) {
	f := newFixture(t, true)
	o := Options{Only: []string{"kernels"}}
	res, err := Build(context.Background(), f.deps, o)
	require.NoError(t, err)

	sim := "apt-get -s -o APT::Get::AutomaticRemove=false remove linux-image-6.8.0-40-generic linux-headers-6.8.0-40"
	f.runner.Responses[sim] = platformtest.Response{Stdout: "Remv linux-image-6.8.0-40-generic [x]\n" +
		"Remv linux-headers-6.8.0-40 [x]\nRemv linux-headers-6.8.0-40-generic [x]\n"}
	err = Executor(f.deps, o)(context.Background(), action(t, res.Plan, "clean.kernels"))
	assert.ErrorContains(t, err, "not only the previewed")
	for _, c := range f.runner.Calls() {
		assert.NotContains(t, c, "apt-get -y", "nothing was removed")
	}

	// When the simulation matches the preview, the removal runs.
	f.runner.Responses[sim] = platformtest.Response{Stdout: "Remv linux-headers-6.8.0-40 [x]\nRemv linux-image-6.8.0-40-generic [x]\n"}
	f.runner.Responses[res.Plan.Actions[0].Target] = platformtest.Response{}
	require.NoError(t, Executor(f.deps, o)(context.Background(), action(t, res.Plan, "clean.kernels")))
	assert.Contains(t, f.runner.Calls(), res.Plan.Actions[0].Target)
}

func TestIsKernelPackage(t *testing.T) {
	for _, k := range []string{"linux-image-6.8.0-40-generic", "linux-headers-6.8.0-40", "linux-hwe-6.5-headers-6.5.0-44",
		"linux-objects-nvidia-535-6.8.0-40-generic", "linux-signatures-nvidia-6.8.0-40-generic", "linux-tools-6.8.0-40",
		"linux-image-unsigned-6.8.0-40-generic", "linux-modules-extra-6.8.0-40-generic",
		"linux-image-6.1.0-18-amd64", "linux-headers-6.1.0-18-common", "linux-image-6.10.11+bpo-amd64",
		"linux-image-6.12.38+deb13-amd64", "linux-image-6.8.0-1012-raspi", "linux-oem-6.5-headers-6.5.0-1027"} {
		assert.True(t, isKernelPackage(k), k)
	}
	for _, p := range []string{"linux-firmware", "linux-libc-dev", "libfoo1", "linux-base", "linux-kbuild-6.1"} {
		assert.False(t, isKernelPackage(p), p)
	}
}

// Metapackages pull in future kernels: they are never "old kernels", so
// --only kernels can't remove them and stop kernel updates.
func TestKernelDetectionNeverSelectsMetapackages(t *testing.T) {
	metas := []string{
		"linux-generic", "linux-generic-hwe-24.04", "linux-generic-hwe-22.04", "linux-image-generic-hwe-24.04",
		"linux-headers-generic-hwe-24.04", "linux-image-generic", "linux-oem-24.04", "linux-oem-22.04d",
		"linux-modules-nvidia-535-generic-hwe-22.04", "linux-tools-generic-hwe-24.04", "linux-image-amd64",
		"linux-headers-amd64", "linux-image-cloud-amd64", "linux-virtual", "linux-lowlatency-hwe-22.04",
	}
	for _, m := range metas {
		assert.False(t, isKernelPackage(m), m)
	}

	sim := "Remv linux-image-6.8.0-40-generic [6.8.0-40.40]\n" +
		"Remv linux-generic-hwe-24.04 [6.8.0-40.40~22.04.3]\n" +
		"Remv linux-image-generic-hwe-24.04 [6.8.0-40.40~22.04.3]\n"
	l := parseAptSimulation(sim)
	assert.Equal(t, []string{"linux-image-6.8.0-40-generic"}, l.kernels)
	assert.Empty(t, l.packages)
	assert.Equal(t, []string{"linux-generic-hwe-24.04", "linux-image-generic-hwe-24.04"}, l.metas)

	for _, m := range metas {
		assert.True(t, isKernelMetapackage(m), m)
	}
	for _, p := range []string{"linux-firmware", "linux-libc-dev", "linux-base", "linux-kbuild-6.1", "linux-tools-common",
		"linux-cloud-tools-common", "linux-sound-base", "libfoo1", "linux-image-6.8.0-40-generic"} {
		assert.False(t, isKernelMetapackage(p), p)
	}
}

// metaSim is aptSim plus a kernel metapackage that apt would autoremove.
const metaSim = aptSim + "Remv linux-generic-hwe-24.04 [6.8.0-40.40~22.04.3]\n"

const (
	metaID     = "clean.packages.meta.linux-generic-hwe-24.04"
	metaRemove = "apt-get -y -o APT::Get::AutomaticRemove=false remove linux-generic-hwe-24.04"
	pkgRemove  = "apt-get -y -o APT::Get::AutomaticRemove=false remove libfoo1 libbar2:amd64"
	kernRemove = "apt-get -y -o APT::Get::AutomaticRemove=false remove linux-image-6.8.0-40-generic linux-headers-6.8.0-40"
)

// metaFixture is a machine whose apt autoremove list holds a metapackage,
// with every simulation and removal answered.
func metaFixture(t *testing.T) *fixture {
	f := newFixture(t, true)
	r := f.runner.Responses
	r["apt-get -s autoremove"] = platformtest.Response{Stdout: metaSim}
	r[`dpkg-query -W -f ${Installed-Size}\n linux-generic-hwe-24.04`] = platformtest.Response{Stdout: "17\n"}
	sim := func(cmd string) string { return strings.Replace(cmd, "apt-get -y", "apt-get -s", 1) }
	r[sim(pkgRemove)] = platformtest.Response{Stdout: "Remv libfoo1 [1]\nRemv libbar2:amd64 [2]\n"}
	r[sim(kernRemove)] = platformtest.Response{Stdout: "Remv linux-image-6.8.0-40-generic [x]\nRemv linux-headers-6.8.0-40 [x]\n"}
	r[sim(metaRemove)] = platformtest.Response{Stdout: "Remv linux-generic-hwe-24.04 [x]\n"}
	for _, c := range []string{pkgRemove, kernRemove, metaRemove} {
		r[c] = platformtest.Response{}
	}
	return f
}

// A kernel metapackage in apt's list is planned as its own opt-in action
// with a warning, and plain `apt-get autoremove` (which would remove it) is
// not used.
func TestKernelMetapackagesAreOptIn(t *testing.T) {
	f := metaFixture(t)
	o := Options{Only: []string{"packages", "kernels"}}
	res, err := Build(context.Background(), f.deps, o)
	require.NoError(t, err)

	assert.Equal(t, []string{"clean.packages", metaID, "clean.kernels"}, ids(res.Plan))
	meta := action(t, res.Plan, metaID)
	assert.True(t, meta.OptIn)
	assert.Equal(t, metaRemove, meta.Target)
	assert.Contains(t, meta.Description, "removing this stops kernel updates")
	assert.Equal(t, int64(17*1024), meta.Bytes)
	assert.False(t, action(t, res.Plan, "clean.packages").OptIn)
	assert.NotContains(t, action(t, res.Plan, "clean.packages").Target, "linux-generic")
	assert.Equal(t, int64(100+200+300000+80000)*1024, res.Plan.TotalBytes(), "opt-in bytes are not counted")
	require.Len(t, res.Warnings, 1)
	assert.Contains(t, res.Warnings[0], "linux-generic-hwe-24.04: removing this stops kernel updates")

	// --only kernels never offers it.
	res, err = Build(context.Background(), f.deps, Options{Only: []string{"kernels"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"clean.kernels"}, ids(res.Plan))
	f.assertUnchanged(t)
}

// --yes removes the packages and old kernels but never the metapackage.
func TestYesNeverRemovesKernelMetapackages(t *testing.T) {
	f := metaFixture(t)
	o := Options{Only: []string{"packages", "kernels"}}
	res, err := Build(context.Background(), f.deps, o)
	require.NoError(t, err)

	decision, chosen, err := confirm.Decide(context.Background(), res.Plan, confirm.Options{Yes: true})
	require.NoError(t, err)
	require.Equal(t, confirm.Proceed, decision)
	results := confirm.Execute(context.Background(), chosen, Executor(f.deps, o), nil)
	for _, r := range results {
		assert.Equal(t, confirm.StatusDone, r.Status, r.ID+": "+r.Error)
	}
	calls := f.runner.Calls()
	assert.Contains(t, calls, pkgRemove)
	assert.Contains(t, calls, kernRemove)
	assert.NotContains(t, calls, metaRemove)
	assert.NotContains(t, calls, "apt-get -y autoremove")
}

// Picked explicitly in the picker, the metapackage is removed (after the
// same apt simulation check). A replayed plan that drops the opt-in mark is
// refused.
func TestPickedKernelMetapackageIsRemoved(t *testing.T) {
	f := metaFixture(t)
	o := Options{Only: []string{"packages"}}
	res, err := Build(context.Background(), f.deps, o)
	require.NoError(t, err)
	meta := action(t, res.Plan, metaID)

	forged := meta
	forged.OptIn = false
	assert.ErrorContains(t, Executor(f.deps, o)(context.Background(), forged), "changed since the preview")
	assert.NotContains(t, f.runner.Calls(), metaRemove)

	pr := &pickPrompter{ids: []string{"clean.packages", metaID}}
	_, chosen, err := confirm.Decide(context.Background(), res.Plan, confirm.Options{Interactive: true, Prompter: pr})
	require.NoError(t, err)
	require.Len(t, chosen, 2)
	for _, r := range confirm.Execute(context.Background(), chosen, Executor(f.deps, o), nil) {
		assert.Equal(t, confirm.StatusDone, r.Status, r.ID+": "+r.Error)
	}
	assert.Contains(t, f.runner.Calls(), metaRemove)
}

// pickPrompter answers the multi-select with fixed IDs.
type pickPrompter struct{ ids []string }

func (p *pickPrompter) Confirm(context.Context, string) (bool, error) { return true, nil }
func (p *pickPrompter) Select(context.Context, string, []confirm.Action) ([]string, error) {
	return p.ids, nil
}

// Hidden dirs below a root are tools (~/.nvm holds npm itself in a
// node_modules), never projects, so they are not searched.
func TestFindNodeModulesSkipsHiddenDirs(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"app/node_modules", ".nvm/versions/node/v20/lib/node_modules", ".vscode/extensions/x/node_modules"} {
		require.NoError(t, os.MkdirAll(filepath.Join(root, d), 0o755))
	}
	got, err := findNodeModules(context.Background(), root)
	require.NoError(t, err)
	assert.Equal(t, []string{filepath.Join(root, "app/node_modules")}, got)
}
