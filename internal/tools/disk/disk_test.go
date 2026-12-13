package disk

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/platform/platformtest"
)

func write(t *testing.T, path string, n int) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(strings.Repeat("x", n)), 0o644))
}

// setAge makes a whole tree look untouched for d.
func setAge(t *testing.T, root string, d time.Duration) {
	t.Helper()
	when := time.Now().Add(-d)
	require.NoError(t, filepath.Walk(root, func(p string, _ os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		return os.Chtimes(p, when, when)
	}))
}

type fixture struct {
	home   string
	fs     *platformtest.RecordingFS
	runner *platformtest.FakeRunner
	deps   Deps
}

// newFixture builds a fake home directory:
//
//	projects/web/node_modules     300 KB, 90 days old (hog)
//	projects/web/dist             100 KB, has package.json (hog)
//	projects/web/node_modules/a/__pycache__  (inside a hog: not separate)
//	projects/rust/target          200 KB, has Cargo.toml (hog)
//	notes/target                  50 KB, no project file (not a hog)
//	.cache/go-build               150 KB (~/.cache hog, go-build inside it)
//	videos/movie                  400 KB
//	link -> outside dir with 1 MB (never followed)
func newFixture(t *testing.T) *fixture {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	home := filepath.Join(base, "home")
	write(t, filepath.Join(home, "projects/web/package.json"), 10)
	write(t, filepath.Join(home, "projects/web/node_modules/a/index.js"), 300_000)
	write(t, filepath.Join(home, "projects/web/node_modules/a/__pycache__/x.pyc"), 10)
	setAge(t, filepath.Join(home, "projects/web/node_modules"), 90*24*time.Hour)
	write(t, filepath.Join(home, "projects/web/dist/app.js"), 100_000)
	write(t, filepath.Join(home, "projects/rust/Cargo.toml"), 10)
	write(t, filepath.Join(home, "projects/rust/target/debug/bin"), 200_000)
	write(t, filepath.Join(home, "notes/target/plan.txt"), 50_000)
	write(t, filepath.Join(home, ".cache/go-build/aa/bb"), 150_000)
	write(t, filepath.Join(home, "videos/movie"), 400_000)
	write(t, filepath.Join(base, "outside/huge"), 1_000_000)
	require.NoError(t, os.Symlink(filepath.Join(base, "outside"), filepath.Join(home, "link")))

	f := &fixture{home: home}
	f.fs = &platformtest.RecordingFS{FS: platform.OSFS{}}
	f.runner = &platformtest.FakeRunner{}
	f.deps = Deps{
		FS:       f.fs,
		Runner:   f.runner,
		Identity: platform.Identity{Home: home, Username: "me"},
	}
	return f
}

func paths[T any](items []T, path func(T) string) []string {
	out := []string{}
	for _, it := range items {
		out = append(out, path(it))
	}
	return out
}

func entryPath(e Entry) string { return e.Path }
func hogPath(h Hog) string     { return h.Kind + " " + h.Path }

func TestScanFindsLargestAndHogs(t *testing.T) {
	f := newFixture(t)
	h := f.home
	rep, err := Scan(context.Background(), f.deps, Options{SkipSystem: true})
	require.NoError(t, err)

	assert.Equal(t, h, rep.Path, "defaults to home")
	assert.Equal(t, []string{
		filepath.Join(h, "projects"), filepath.Join(h, "videos"), filepath.Join(h, ".cache"), filepath.Join(h, "notes"),
	}, paths(rep.Largest, entryPath), "biggest first; the symlink is not a directory")
	assert.Equal(t, []string{
		"node_modules " + filepath.Join(h, "projects/web/node_modules"),
		"target " + filepath.Join(h, "projects/rust/target"),
		"~/.cache " + filepath.Join(h, ".cache"),
		"dist " + filepath.Join(h, "projects/web/dist"),
	}, paths(rep.Hogs, hogPath))
	assert.Equal(t, 4, rep.HogsCount)
	assert.Less(t, rep.TotalBytes, int64(1_000_000+1_200_000), "the 1 MB behind the symlink is not counted")
	assert.GreaterOrEqual(t, rep.TotalBytes, int64(1_200_000))
	assert.Equal(t, int64(10), rep.Files) // 9 files + the symlink

	nm := rep.Hogs[0]
	assert.GreaterOrEqual(t, nm.AgeSeconds, int64(89*24*3600))
	assert.Equal(t, int64(2), nm.Files)
}

func TestScanFilters(t *testing.T) {
	f := newFixture(t)
	rep, err := Scan(context.Background(), f.deps, Options{Top: 2, MinSize: 120_000, OlderThan: 30 * 24 * time.Hour, SkipSystem: true})
	require.NoError(t, err)
	assert.Len(t, rep.Largest, 2)
	assert.Equal(t, []string{"node_modules " + filepath.Join(f.home, "projects/web/node_modules")},
		paths(rep.Hogs, hogPath), "only the old one survives --older-than")
	assert.Equal(t, 1, rep.HogsCount)
}

func TestScanSubdirAndErrors(t *testing.T) {
	f := newFixture(t)
	rep, err := Scan(context.Background(), f.deps, Options{Path: filepath.Join(f.home, ".cache"), SkipSystem: true})
	require.NoError(t, err)
	assert.Equal(t, []string{"~/.cache/go-build " + filepath.Join(f.home, ".cache/go-build")}, paths(rep.Hogs, hogPath),
		"go-build is reported on its own when scanning ~/.cache")

	_, err = Scan(context.Background(), f.deps, Options{Path: filepath.Join(f.home, "nope")})
	assert.Equal(t, apperr.CodeUsage, apperr.CodeOf(err))
	_, err = Scan(context.Background(), f.deps, Options{Path: filepath.Join(f.home, "videos/movie")})
	assert.Equal(t, apperr.CodeUsage, apperr.CodeOf(err))
}

func TestScanHardLinksAcrossDirsCountedOnce(t *testing.T) {
	f := newFixture(t)
	before, err := Scan(context.Background(), f.deps, Options{SkipSystem: true})
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(f.home, "backup"), 0o755))
	require.NoError(t, os.Link(filepath.Join(f.home, "videos/movie"), filepath.Join(f.home, "backup/movie")))
	after, err := Scan(context.Background(), f.deps, Options{SkipSystem: true})
	require.NoError(t, err)
	assert.Less(t, after.TotalBytes-before.TotalBytes, int64(100_000), "only the new dir's own block is added")
}

func TestScanSystemCategories(t *testing.T) {
	f := newFixture(t)
	f.runner.Installed = map[string]bool{"journalctl": true}
	f.runner.Responses = map[string]platformtest.Response{
		"journalctl --disk-usage": {Stdout: "Archived and active journals take up 64.0M in the file system.\n"},
	}
	rep, err := Scan(context.Background(), f.deps, Options{})
	require.NoError(t, err)
	require.Len(t, rep.System, 4)
	byCat := map[string]SystemEntry{}
	for _, s := range rep.System {
		byCat[s.Category] = s
		assert.Equal(t, "tw clean --only "+s.Category, s.Hint)
	}
	assert.True(t, byCat["journal"].Available)
	assert.Equal(t, int64(64<<20), byCat["journal"].Bytes)
	assert.False(t, byCat["apt"].Available)
	assert.Equal(t, "apt-get not found", byCat["apt"].Detail)
	assert.False(t, byCat["docker"].Available)

	assert.Equal(t, []string{"journalctl --disk-usage"}, f.runner.Calls(), "only read-only probes")
	assert.Empty(t, f.fs.Mutations())
}

func TestPlanDeleteAllowsOnlyReportedDirs(t *testing.T) {
	f := newFixture(t)
	h := f.home
	rep, err := Scan(context.Background(), f.deps, Options{SkipSystem: true})
	require.NoError(t, err)

	nm := filepath.Join(h, "projects/web/node_modules")
	plan := PlanDelete([]string{
		nm,
		filepath.Join(h, "videos") + "/", // cleaned to the Largest entry
		nm,                               // duplicate: ignored
		h,
		"/",
		filepath.Join(h, "projects/web/src"), // not in the report
		filepath.Join(h, "link"),             // not a directory entry
		"relative/path",
	}, rep)
	require.NoError(t, plan.Validate())

	blocked := map[string]string{}
	for _, a := range plan.Actions {
		blocked[a.Target] = a.Blocked
	}
	assert.Equal(t, map[string]string{
		nm:                                   "",
		filepath.Join(h, "videos"):           "",
		h:                                    "is the scanned directory itself",
		"/":                                  "refusing to delete /",
		filepath.Join(h, "projects/web/src"): "not in the scan report",
		filepath.Join(h, "link"):             "not in the scan report",
		"relative/path":                      "refusing to delete relative/path",
	}, blocked)
	assert.Equal(t, "delete 2 director(ies)", plan.Summary)
	assert.Equal(t, rep.Hogs[0].Bytes, plan.Actions[0].Bytes)
	assert.Equal(t, confirm.ID("disk", "delete", nm), plan.Actions[0].ID)
	assert.Contains(t, plan.Actions[0].Description, "node_modules, unchanged for")

	// Building the plan (the --dry-run path) changed nothing.
	assert.Empty(t, f.fs.Mutations())
	assert.Empty(t, f.runner.Calls())
	assert.FileExists(t, filepath.Join(nm, "a/index.js"))
	assert.FileExists(t, filepath.Join(h, "videos/movie"))
}

func TestPlanDeleteRefusesHomeAndItsParents(t *testing.T) {
	f := newFixture(t)
	parent := filepath.Dir(f.home)
	rep, err := Scan(context.Background(), f.deps, Options{Path: parent, SkipSystem: true})
	require.NoError(t, err)
	require.Contains(t, paths(rep.Largest, entryPath), f.home)

	plan := PlanDelete([]string{f.home, parent, filepath.Join(parent, "outside")}, rep)
	assert.Equal(t, "is your home directory", plan.Actions[0].Blocked)
	assert.Equal(t, "is the scanned directory itself", plan.Actions[1].Blocked)
	// A plain directory outside home is not deletable (only hogs are).
	assert.Contains(t, plan.Actions[2].Blocked, "outside your home directory")

	// Scanning / and choosing a parent of home is refused too.
	rep.Path = "/"
	assert.Equal(t, "contains your home directory", PlanDelete([]string{parent}, Report{
		Path: "/", Home: f.home, Largest: []Entry{{Path: parent}},
	}).Actions[0].Blocked)

	// A report without home (e.g. hand-made JSON) blocks everything.
	rep.Home = ""
	assert.Contains(t, PlanDelete([]string{filepath.Join(parent, "outside")}, rep).Actions[0].Blocked, "incomplete")
}

func TestPlanDeleteIDsStayUnique(t *testing.T) {
	rep := Report{Path: "/home/me/data", Home: "/home/me", Largest: []Entry{{Path: "/home/me/data/My App"}, {Path: "/home/me/data/my-app"}}}
	plan := PlanDelete([]string{"/home/me/data/My App", "/home/me/data/my-app"}, rep)
	require.NoError(t, plan.Validate())
	assert.Len(t, plan.Runnable(), 2)
}

func TestExecutorDeletesApprovedDirs(t *testing.T) {
	f := newFixture(t)
	rep, err := Scan(context.Background(), f.deps, Options{SkipSystem: true})
	require.NoError(t, err)
	nm := filepath.Join(f.home, "projects/web/node_modules")
	plan := PlanDelete([]string{nm, f.home}, rep)

	results := confirm.Execute(context.Background(), plan.Runnable(), Executor(f.deps, rep), nil)
	require.Len(t, results, 1)
	assert.Equal(t, confirm.StatusDone, results[0].Status, results[0].Error)
	assert.Equal(t, []string{"remove " + nm}, f.fs.Mutations())
	assert.NoDirExists(t, nm)
	assert.FileExists(t, filepath.Join(f.home, "projects/web/package.json"))
}

func TestExecutorRefusesForgedOrSwappedPaths(t *testing.T) {
	f := newFixture(t)
	rep, err := Scan(context.Background(), f.deps, Options{SkipSystem: true})
	require.NoError(t, err)
	run := Executor(f.deps, rep)
	ctx := context.Background()

	// Not from the report, wrong kind, home itself.
	for _, a := range []confirm.Action{
		{ID: "disk.delete.x", Kind: confirm.KindDelete, Target: filepath.Join(f.home, "projects/web/src")},
		{ID: "disk.delete.x", Kind: confirm.KindDelete, Target: f.home},
		{ID: "disk.delete.x", Kind: confirm.KindExec, Target: filepath.Join(f.home, "videos")},
		{ID: "clean.cache.npm", Kind: confirm.KindDelete, Target: filepath.Join(f.home, "videos")},
	} {
		assert.Error(t, run(ctx, a), a.Target)
	}

	// The dir was replaced by a symlink after the scan.
	videos := filepath.Join(f.home, "videos")
	require.NoError(t, os.Rename(videos, videos+".real"))
	require.NoError(t, os.Symlink(videos+".real", videos))
	err = run(ctx, confirm.Action{ID: confirm.ID("disk", "delete", videos), Kind: confirm.KindDelete, Target: videos})
	assert.ErrorContains(t, err, "symlink")

	assert.Empty(t, f.fs.Mutations())
	assert.FileExists(t, filepath.Join(videos+".real", "movie"))
}

// Review findings: system directories, mount points, other users' homes and
// non-hog directories outside home are never deletable, even when scanned
// with sudo from /.
func TestPlanDeleteProtectsSystemPaths(t *testing.T) {
	rep := Report{Path: "/", Home: "/home/me",
		Largest: []Entry{{Path: "/usr"}, {Path: "/var"}, {Path: "/mnt"}, {Path: "/opt"}, {Path: "/data"}},
		Hogs: []Hog{
			{Kind: "node_modules", Entry: Entry{Path: "/usr/lib/node_modules"}},
			{Kind: "node_modules", Entry: Entry{Path: "/var/lib/app/node_modules"}},
			{Kind: "node_modules", Entry: Entry{Path: "/mnt/disk/node_modules"}},
			{Kind: "node_modules", Entry: Entry{Path: "/home/bob"}},
			{Kind: "target", Entry: Entry{Path: "/mnt/disk/code/rust/target"}},
		},
	}
	all := []string{"/usr", "/var", "/mnt", "/opt", "/data", "/usr/lib/node_modules", "/var/lib/app/node_modules",
		"/mnt/disk/node_modules", "/home/bob", "/mnt/disk/code/rust/target"}
	plan := PlanDelete(all, rep)
	var runnable []string
	for _, a := range plan.Runnable() {
		runnable = append(runnable, a.Target)
	}
	// Only real hogs on a mounted disk (below /mnt/<disk>) survive; system
	// trees, mount points, other homes and plain directories are refused.
	assert.Equal(t, []string{"/mnt/disk/node_modules", "/mnt/disk/code/rust/target"}, runnable)
}

// A home given with a trailing slash (or through a symlink) must still be
// recognized as home.
func TestPlanDeleteNormalizesHome(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "home-link")
	require.NoError(t, os.Symlink(real, link))

	for _, home := range []string{real + "/", link} {
		rep := Report{Path: filepath.Dir(real), Home: home, Largest: []Entry{{Path: real}}}
		assert.Equal(t, "is your home directory", PlanDelete([]string{real}, rep).Actions[0].Blocked, home)
	}
}

func TestPlanDeleteBlocksNestedSelections(t *testing.T) {
	rep := Report{Path: "/home/me", Home: "/home/me",
		Largest: []Entry{{Path: "/home/me/code"}},
		Hogs:    []Hog{{Kind: "node_modules", Entry: Entry{Path: "/home/me/code/web/node_modules", Bytes: 10}}},
	}
	plan := PlanDelete([]string{"/home/me/code/web/node_modules", "/home/me/code"}, rep)
	assert.Contains(t, plan.Actions[0].Blocked, "also selected")
	assert.Empty(t, plan.Actions[1].Blocked)
}
