package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/testutil"
	"github.com/shariffcc/toolwright/internal/tools/dupes"
)

func dupesSampleReport() dupes.Report {
	at := func(m time.Month, d int) time.Time { return time.Date(2025, m, d, 10, 30, 0, 0, time.UTC) }
	return dupes.Report{
		Dir: "/home/you", Home: "/home/you", MinSize: 1 << 20, KeepRule: dupes.KeepRule,
		Groups: []dupes.Group{
			{
				Size: 700 << 20, Wasted: 1400 << 20,
				SHA256: "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
				Files: []dupes.File{
					{Path: "/home/you/Videos/talk.mp4", ModTime: at(3, 1), Keep: true},
					{Path: "/home/you/Downloads/talk.mp4", ModTime: at(6, 12)},
					{Path: "/home/you/Downloads/talk (1).mp4", ModTime: at(6, 12)},
				},
			},
			{
				Size: 4 << 20, Wasted: 4 << 20,
				SHA256: "60303ae22b998861bce3b28f33eec1be758a213c86c93c076dbe9f558c11c752",
				Files: []dupes.File{
					{Path: "/home/you/Pictures/cat.jpg", ModTime: at(1, 5), Keep: true},
					{Path: "/home/you/Desktop/cat.jpg", ModTime: at(2, 9)},
				},
			},
		},
		Scanned: 5321, Duplicates: 3, WastedBytes: 1404 << 20,
	}
}

func TestRenderDupesGolden(t *testing.T) {
	r, buf := plainRenderer()
	renderDupes(r, dupesSampleReport())
	testutil.Golden(t, "dupes_plain", buf.Bytes())

	var js bytes.Buffer
	require.NoError(t, output.WriteJSON(&js, output.NewEnvelope("dupes", "dev", dupesSampleReport(), nil, nil)))
	testutil.Golden(t, "dupes_json", js.Bytes())
}

func TestRenderDupesNone(t *testing.T) {
	r, buf := plainRenderer()
	renderDupes(r, dupes.Report{Dir: "/home/you/x", Home: "/home/you", MinSize: 1 << 20, Scanned: 12, Errors: 2})
	assert.Contains(t, buf.String(), "No duplicate files of 1.0 MiB or more under ~/x (12 files compared)")
	assert.Contains(t, buf.String(), "2 entries could not be read")
}

// dupesTree makes two copies of the same 2 MiB file (one older) and a
// different file of the same size, under the temp HOME.
func dupesTree(t *testing.T) (dir, keep, extra, other string) {
	t.Helper()
	dir = filepath.Join(os.Getenv("HOME"), "stuff")
	data := bytes.Repeat([]byte("dupes!"), (2<<20)/6)
	keep, extra, other = filepath.Join(dir, "a", "orig.bin"), filepath.Join(dir, "b", "copy.bin"), filepath.Join(dir, "other.bin")
	for _, p := range []string{keep, extra} {
		mkfile(t, p, 0)
		require.NoError(t, os.WriteFile(p, data, 0o600))
	}
	mkfile(t, other, len(data))
	old := time.Now().Add(-48 * time.Hour)
	require.NoError(t, os.Chtimes(keep, old, old))
	return dir, keep, extra, other
}

func TestDupesListsGroups(t *testing.T) {
	isolate(t)
	dir, keep, extra, _ := dupesTree(t)

	code, out, _ := run(t, "dupes", dir, "--json")
	require.Equal(t, apperr.ExitOK, code, out)
	var env struct {
		Data dupes.Report `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	require.Len(t, env.Data.Groups, 1)
	g := env.Data.Groups[0]
	assert.Equal(t, keep, g.Files[0].Path)
	assert.True(t, g.Files[0].Keep)
	assert.Equal(t, extra, g.Files[1].Path)
	assert.Equal(t, int64(1<<20), env.Data.MinSize, "default [dupes] min_size")

	// Default dir is the home directory.
	code, out, _ = run(t, "dupes", "--plain")
	require.Equal(t, apperr.ExitOK, code, out)
	assert.Contains(t, out, "~/stuff/b/copy.bin")
	assert.Contains(t, out, "Keep rule: oldest modification time")

	// --min-size above the file size: nothing.
	code, out, _ = run(t, "dupes", dir, "--min-size", "10M", "--json")
	require.Equal(t, apperr.ExitOK, code, out)
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	assert.Empty(t, env.Data.Groups)
}

// TestDupesDeleteDryRunAndYesDeleteNothing: --dry-run shows the plan, and
// --yes deletes nothing because every copy is opt-in (and says so).
func TestDupesDeleteDryRunAndYesDeleteNothing(t *testing.T) {
	isolate(t)
	dir, keep, extra, other := dupesTree(t)

	code, out, _ := run(t, "dupes", dir, "--delete", "--dry-run", "--json")
	require.Equal(t, apperr.ExitOK, code, out)
	var o struct {
		Data confirm.Outcome `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &o))
	require.Len(t, o.Data.Plan.Actions, 1)
	act := o.Data.Plan.Actions[0]
	assert.Equal(t, extra, act.Target)
	assert.True(t, act.OptIn)
	assert.Equal(t, confirm.ID("dupes", "delete", extra), act.ID)
	assert.True(t, o.Data.DryRun)

	code, out, stderr := run(t, "dupes", dir, "--delete", "--yes")
	require.Equal(t, apperr.ExitOK, code, out)
	assert.Contains(t, stderr, "--yes deletes nothing")
	assert.Contains(t, stderr, "nothing to do")

	// No terminal and no --yes: still nothing, and no hang.
	code, _, _ = run(t, "dupes", dir, "--delete")
	assert.Equal(t, apperr.ExitOK, code)

	for _, p := range []string{keep, extra, other} {
		assert.FileExists(t, p)
	}
}

func TestDupesUsageErrors(t *testing.T) {
	isolate(t)
	for _, args := range [][]string{
		{"dupes", "--min-size", "lots"},
		{"dupes", filepath.Join(os.Getenv("HOME"), "missing")},
		{"dupes", "a", "b"},
	} {
		code, _, _ := run(t, args...)
		assert.Equal(t, apperr.ExitUsage, code, "%v", args)
	}
}

func TestDupesIsListedInHelp(t *testing.T) {
	isolate(t)
	_, out, _ := run(t, "--help")
	assert.Contains(t, out, "dupes")
}
