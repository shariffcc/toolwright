package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/testutil"
	"github.com/shariffcc/toolwright/internal/tools/disk"
)

func TestRenderDiskGolden(t *testing.T) {
	r, buf := plainRenderer()
	renderDisk(r, disk.Report{
		Path: "/home/you", Home: "/home/you", TotalBytes: 120 << 30, Files: 812345,
		Largest: []disk.Entry{
			{Path: "/home/you/projects", Bytes: 60 << 30, Files: 500000},
			{Path: "/home/you/.cache", Bytes: 12 << 30, Files: 90000},
		},
		Hogs: []disk.Hog{
			{Kind: "node_modules", Entry: disk.Entry{Path: "/home/you/projects/web/node_modules", Bytes: 900 << 20}, AgeSeconds: 45 * 86400},
			{Kind: "target", Entry: disk.Entry{Path: "/home/you/projects/cli/target", Bytes: 3 << 30}, AgeSeconds: 3 * 86400},
		},
		HogsCount: 5, HogsBytes: 6 << 30,
		System: []disk.SystemEntry{
			{Category: "docker", Bytes: 7 << 30, Available: true, Hint: "tw clean --only docker"},
			{Category: "snaps", Detail: "snap not found"},
		},
		Errors: 3,
	})
	testutil.Golden(t, "disk_plain", buf.Bytes())
}

// noDocker points the docker client at a socket that doesn't exist, so tests
// never talk to a real daemon.
func noDocker(t *testing.T) {
	t.Setenv("DOCKER_HOST", "unix://"+filepath.Join(t.TempDir(), "none.sock"))
}

func mkfile(t *testing.T, path string, size int) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, make([]byte, size), 0o600))
}

func TestDiskReportsHogsWithoutDeleting(t *testing.T) {
	isolate(t)
	noDocker(t)
	root := t.TempDir()
	mkfile(t, filepath.Join(root, "web", "node_modules", "react", "index.js"), 64<<10)
	mkfile(t, filepath.Join(root, "web", "src", "app.js"), 1<<10)

	// Not a terminal: report only, even with --yes.
	code, out, _ := run(t, "disk", root, "--yes", "--json")
	require.Equal(t, apperr.ExitOK, code, out)
	var env struct {
		Data disk.Report `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	require.NotEmpty(t, env.Data.Hogs)
	assert.Equal(t, "node_modules", env.Data.Hogs[0].Kind)
	assert.DirExists(t, filepath.Join(root, "web", "node_modules"))
}

func TestDiskUsageErrors(t *testing.T) {
	isolate(t)
	for _, args := range [][]string{
		{"disk", "--min-size", "lots"},
		{"disk", "--older-than", "soon"},
		{"disk", "--top", "0"},
	} {
		code, _, _ := run(t, args...)
		assert.Equal(t, apperr.ExitUsage, code, "%v", args)
	}
}

func TestCleanUnknownCategoryIsUsageError(t *testing.T) {
	isolate(t)
	code, _, stderr := run(t, "clean", "--only", "bogus")
	assert.Equal(t, apperr.ExitUsage, code)
	assert.Contains(t, stderr, "unknown clean category")
}

// TestCleanCachesDryRunThenYes proves --dry-run deletes nothing, a script
// without --yes is refused (exit 5), and --yes deletes only the planned
// cache. Everything lives in a temp HOME.
func TestCleanCachesDryRunThenYes(t *testing.T) {
	isolate(t)
	noDocker(t)
	home := os.Getenv("HOME")
	cache := filepath.Join(home, ".cache", "go-build")
	mkfile(t, filepath.Join(cache, "00", "obj"), 32<<10)
	keep := filepath.Join(home, ".cache", "other", "file")
	mkfile(t, keep, 10)

	code, out, _ := run(t, "clean", "--only", "caches", "--dry-run", "--json")
	require.Equal(t, apperr.ExitOK, code, out)
	var o struct {
		Data confirm.Outcome `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &o))
	require.Len(t, o.Data.Plan.Actions, 1)
	assert.Equal(t, cache, o.Data.Plan.Actions[0].Target)
	assert.DirExists(t, cache, "dry run deletes nothing")

	code, _, _ = run(t, "clean", "--only", "caches")
	assert.Equal(t, apperr.ExitAborted, code, "no terminal and no --yes: refuse")
	assert.DirExists(t, cache)

	code, out, _ = run(t, "clean", "--only", "caches", "--yes", "--json")
	require.Equal(t, apperr.ExitOK, code, out)
	assert.NoDirExists(t, cache)
	assert.FileExists(t, keep, "only the planned cache is removed")
}

func TestCleanOldNodeModulesUnderProjectRoot(t *testing.T) {
	cfgPath := isolate(t)
	noDocker(t)
	root := t.TempDir()
	nm := filepath.Join(root, "old-app", "node_modules")
	mkfile(t, filepath.Join(nm, "pkg", "index.js"), 4<<10)
	old := time.Now().Add(-90 * 24 * time.Hour)
	require.NoError(t, filepath.Walk(nm, func(p string, _ os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		return os.Chtimes(p, old, old)
	}))
	require.NoError(t, os.MkdirAll(filepath.Dir(cfgPath), 0o755))
	require.NoError(t, os.WriteFile(cfgPath, []byte("[general]\nproject_roots = [\""+root+"\"]\n"), 0o600))

	code, out, _ := run(t, "clean", "--only", "node_modules", "--dry-run", "--json")
	require.Equal(t, apperr.ExitOK, code, out)
	assert.Contains(t, out, nm)
	assert.DirExists(t, nm)

	// Raising --older-than above its age leaves nothing to do.
	code, out, _ = run(t, "clean", "--only", "node_modules", "--older-than", "120d", "--dry-run", "--json")
	require.Equal(t, apperr.ExitOK, code, out)
	assert.NotContains(t, out, nm)
}
