package dupes

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/platform"
)

// put writes data to dir/rel with the given age (mtime).
func put(t *testing.T, dir, rel string, data []byte, age time.Duration) string {
	t.Helper()
	p := filepath.Join(dir, rel)
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, data, 0o644))
	when := time.Now().Add(-age)
	require.NoError(t, os.Chtimes(p, when, when))
	return p
}

// content returns n bytes of a repeating pattern starting with seed.
func content(seed byte, n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = seed + byte(i%7)
	}
	return b
}

func find(t *testing.T, dir string, o Options) Report {
	t.Helper()
	o.Dir = dir
	rep, err := Find(context.Background(), Deps{Identity: platform.Identity{Home: dir}}, o)
	require.NoError(t, err)
	return rep
}

func paths(g Group) []string {
	var out []string
	for _, f := range g.Files {
		out = append(out, f.Path)
	}
	return out
}

func TestGroupingBySizeThenPartialThenFullHash(t *testing.T) {
	dir := t.TempDir()
	big := content('a', 200<<10)
	// Same size, different content.
	put(t, dir, "size/one", content('x', 5000), 0)
	put(t, dir, "size/two", content('y', 5000), 0)
	// Same first 64 KiB, different tail.
	tail := append([]byte{}, big...)
	tail[len(tail)-1] ^= 0xff
	put(t, dir, "tail/a", big, 0)
	put(t, dir, "tail/b", tail, 0)
	// Real duplicates: three big copies and two small ones.
	put(t, dir, "big/1", big, 3*time.Hour)
	put(t, dir, "big/2", big, 2*time.Hour)
	put(t, dir, "small/1", content('s', 3000), time.Hour)
	put(t, dir, "small/copy", content('s', 3000), 2*time.Hour)
	// Empty files are never duplicates.
	put(t, dir, "empty/1", nil, 0)
	put(t, dir, "empty/2", nil, 0)
	// .git and node_modules are skipped.
	put(t, dir, ".git/objects/x", content('s', 3000), 0)
	put(t, dir, "web/node_modules/x", content('s', 3000), 0)

	rep := find(t, dir, Options{MinSize: 1})
	require.Len(t, rep.Groups, 2)

	// Sorted by wasted space. tail/a is a third copy of big/1 (tail/b is not).
	g := rep.Groups[0]
	assert.Equal(t, int64(200<<10), g.Size)
	assert.Equal(t, []string{filepath.Join(dir, "big/1"), filepath.Join(dir, "big/2"), filepath.Join(dir, "tail/a")}, paths(g))
	assert.Equal(t, int64(2*200<<10), g.Wasted)
	assert.True(t, g.Files[0].Keep)
	assert.False(t, g.Files[1].Keep)
	assert.Len(t, g.SHA256, 64)

	small := rep.Groups[1]
	assert.Equal(t, []string{filepath.Join(dir, "small/copy"), filepath.Join(dir, "small/1")}, paths(small), "oldest first")
	assert.Equal(t, 3, rep.Duplicates)
	assert.Equal(t, int64(2*200<<10+3000), rep.WastedBytes)
	assert.Equal(t, KeepRule, rep.KeepRule)

	// --min-size leaves out the small group.
	rep = find(t, dir, Options{MinSize: 100 << 10})
	require.Len(t, rep.Groups, 1)
	assert.Equal(t, int64(200<<10), rep.Groups[0].Size)
}

func TestHardLinksCountOnceAndSymlinksAreIgnored(t *testing.T) {
	dir := t.TempDir()
	a := put(t, dir, "a", content('h', 4000), 0)
	require.NoError(t, os.Link(a, filepath.Join(dir, "hardlink")))
	require.NoError(t, os.Symlink(a, filepath.Join(dir, "symlink")))
	outside := t.TempDir()
	put(t, outside, "copy", content('h', 4000), 0)
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "linked-dir")))

	rep := find(t, dir, Options{MinSize: 1})
	assert.Empty(t, rep.Groups, "a hard link is the same file; links are never followed")
	assert.Equal(t, int64(1), rep.Scanned)

	// A real copy next to the hard-linked pair makes one group of two.
	put(t, dir, "z-copy", content('h', 4000), 0)
	rep = find(t, dir, Options{MinSize: 1})
	require.Len(t, rep.Groups, 1)
	assert.Len(t, rep.Groups[0].Files, 2)
}

func TestKeepRule(t *testing.T) {
	now := time.Now()
	files := []File{
		{Path: "/z/long/name", ModTime: now},
		{Path: "/b/x", ModTime: now},
		{Path: "/a/x", ModTime: now},
		{Path: "/newer", ModTime: now.Add(time.Hour)},
		{Path: "/a/very/long/oldest", ModTime: now.Add(-time.Hour)},
	}
	SortByKeepRule(files)
	var got []string
	for _, f := range files {
		got = append(got, f.Path)
	}
	assert.Equal(t, []string{"/a/very/long/oldest", "/a/x", "/b/x", "/z/long/name", "/newer"}, got)
}

func TestFindErrors(t *testing.T) {
	_, err := Find(context.Background(), Deps{}, Options{})
	assert.Equal(t, apperr.CodeUsage, apperr.CodeOf(err))
	_, err = Find(context.Background(), Deps{}, Options{Dir: filepath.Join(t.TempDir(), "missing")})
	assert.Equal(t, apperr.CodeUsage, apperr.CodeOf(err))
	f := put(t, t.TempDir(), "file", []byte("x"), 0)
	_, err = Find(context.Background(), Deps{}, Options{Dir: f})
	assert.Equal(t, apperr.CodeUsage, apperr.CodeOf(err))
}

// threeCopies makes a group keep (oldest), b, c and returns the report.
func threeCopies(t *testing.T) (dir string, rep Report) {
	t.Helper()
	dir = t.TempDir()
	data := content('d', 100<<10)
	put(t, dir, "keep", data, 3*time.Hour)
	put(t, dir, "b", data, 2*time.Hour)
	put(t, dir, "c", data, time.Hour)
	rep = find(t, dir, Options{MinSize: 1})
	require.Len(t, rep.Groups, 1)
	require.Equal(t, filepath.Join(dir, "keep"), rep.Groups[0].Files[0].Path)
	return dir, rep
}

func TestPlanIsOptInAndNeverHasTheKeeper(t *testing.T) {
	dir, rep := threeCopies(t)
	plan := PlanDelete(rep)
	require.NoError(t, plan.Validate())
	require.Len(t, plan.Actions, 2)
	for _, a := range plan.Actions {
		assert.True(t, a.OptIn)
		assert.Equal(t, confirm.KindDelete, a.Kind)
		assert.NotEqual(t, filepath.Join(dir, "keep"), a.Target)
		assert.Equal(t, confirm.ID("dupes", "delete", a.Target), a.ID)
		assert.Equal(t, int64(100<<10), a.Bytes)
	}

	// --dry-run stops at the plan; --yes runs only non-opt-in actions, of
	// which there are none.
	d, _, err := confirm.Decide(context.Background(), plan, confirm.Options{DryRun: true})
	require.NoError(t, err)
	assert.Equal(t, confirm.DryRun, d)
	d, chosen, err := confirm.Decide(context.Background(), plan, confirm.Options{Yes: true})
	require.NoError(t, err)
	assert.Equal(t, confirm.NothingToDo, d)
	assert.Empty(t, chosen)
	for _, name := range []string{"keep", "b", "c"} {
		assert.FileExists(t, filepath.Join(dir, name))
	}
}

func TestExecutorDeletesPickedCopies(t *testing.T) {
	dir, rep := threeCopies(t)
	plan := PlanDelete(rep)
	run := Executor(Deps{}, rep)
	for _, a := range plan.Actions {
		require.NoError(t, run(context.Background(), a))
	}
	assert.FileExists(t, filepath.Join(dir, "keep"))
	assert.NoFileExists(t, filepath.Join(dir, "b"))
	assert.NoFileExists(t, filepath.Join(dir, "c"))
}

func TestExecutorRehashesBeforeDeleting(t *testing.T) {
	dir, rep := threeCopies(t)
	plan := PlanDelete(rep)
	run := Executor(Deps{}, rep)

	// The target changed (same size, different content) since the scan.
	b := filepath.Join(dir, "b")
	changed := content('d', 100<<10)
	changed[500] ^= 1
	require.NoError(t, os.WriteFile(b, changed, 0o644))
	err := run(context.Background(), plan.Actions[0])
	assert.ErrorContains(t, err, "changed since the scan")
	assert.FileExists(t, b)

	// The kept copy changed: nothing is deleted.
	keep := filepath.Join(dir, "keep")
	require.NoError(t, os.WriteFile(keep, bytes.Repeat([]byte{'z'}, 100<<10), 0o644))
	err = run(context.Background(), plan.Actions[1])
	assert.ErrorContains(t, err, "kept copy")
	assert.FileExists(t, filepath.Join(dir, "c"))
}

func TestExecutorNeverDeletesTheLastCopy(t *testing.T) {
	dir, rep := threeCopies(t)
	plan := PlanDelete(rep)
	run := Executor(Deps{}, rep)

	// The kept copy is gone: the others stay.
	require.NoError(t, os.Remove(filepath.Join(dir, "keep")))
	for _, a := range plan.Actions {
		err := run(context.Background(), a)
		assert.ErrorContains(t, err, "is gone")
	}
	assert.FileExists(t, filepath.Join(dir, "b"))
	assert.FileExists(t, filepath.Join(dir, "c"))

	// A forged action for the keeper is refused.
	dir, rep = threeCopies(t)
	run = Executor(Deps{}, rep)
	keep := filepath.Join(dir, "keep")
	forged := confirm.Action{ID: confirm.ID("dupes", "delete", keep), Kind: confirm.KindDelete, Target: keep, OptIn: true}
	assert.ErrorContains(t, run(context.Background(), forged), "not a duplicate from this scan")
	// Pointing a real ID at another path is refused too.
	plan = PlanDelete(rep)
	forged = plan.Actions[0]
	forged.Target = keep
	assert.ErrorContains(t, run(context.Background(), forged), "not a duplicate from this scan")
	assert.FileExists(t, keep)
}

func TestExecutorRefusesSymlinkSwap(t *testing.T) {
	dir, rep := threeCopies(t)
	plan := PlanDelete(rep)
	b := filepath.Join(dir, "b")
	require.NoError(t, os.Remove(b))
	require.NoError(t, os.Symlink(filepath.Join(dir, "keep"), b))
	err := Executor(Deps{}, rep)(context.Background(), plan.Actions[0])
	assert.ErrorContains(t, err, "no longer a regular file")
	_, err = os.Lstat(b)
	assert.NoError(t, err, "the link is left alone")
}

func TestPlanIDsStayUnique(t *testing.T) {
	dir := t.TempDir()
	data := content('u', 2000)
	put(t, dir, "orig", data, time.Hour)
	put(t, dir, "Фото.jpg", data, 0)
	put(t, dir, "Отчёт.jpg", data, 0)
	rep := find(t, dir, Options{MinSize: 1})
	plan := PlanDelete(rep)
	require.NoError(t, plan.Validate())
	require.Len(t, plan.Actions, 2)
	run := Executor(Deps{}, rep)
	for _, a := range plan.Actions {
		require.NoError(t, run(context.Background(), a))
	}
	assert.FileExists(t, filepath.Join(dir, "orig"))
}

// A folder holding a copy is replaced by a link to the kept copy's folder:
// both paths now read the kept file, but its inode is not the one scanned
// for the copy, so nothing is deleted.
func TestExecutorRefusesParentSymlinkSwap(t *testing.T) {
	dir := t.TempDir()
	data := content('p', 50<<10)
	keep := put(t, dir, "a/f", data, time.Hour)
	put(t, dir, "b/f", data, 0)
	rep := find(t, dir, Options{MinSize: 1})
	require.Len(t, rep.Groups, 1)
	require.Equal(t, keep, rep.Groups[0].Files[0].Path)
	plan := PlanDelete(rep)
	require.Len(t, plan.Actions, 1)

	require.NoError(t, os.Rename(filepath.Join(dir, "b"), filepath.Join(dir, "b-moved")))
	require.NoError(t, os.Symlink(filepath.Join(dir, "a"), filepath.Join(dir, "b")))

	err := Executor(Deps{}, rep)(context.Background(), plan.Actions[0])
	assert.ErrorContains(t, err, "changed since the scan")
	assert.FileExists(t, keep, "the last copy survives")
	assert.FileExists(t, filepath.Join(dir, "b-moved", "f"))
}

// The Trash is never scanned: a trashed copy (with its old mtime) must not
// become the kept copy while the live one is offered for deletion.
func TestTrashIsSkipped(t *testing.T) {
	home := t.TempDir()
	data := content('t', 20<<10)
	put(t, home, ".local/share/Trash/files/photo.jpg", data, 400*24*time.Hour)
	put(t, home, "media/.Trash-1000/files/photo.jpg", data, 400*24*time.Hour)
	put(t, home, "media/.Trash/photo.jpg", data, 400*24*time.Hour)
	put(t, home, "Pictures/photo.jpg", data, 0)
	rep := find(t, home, Options{MinSize: 1})
	assert.Empty(t, rep.Groups)
	assert.Equal(t, int64(1), rep.Scanned)
}

// With a symlinked home (e.g. /home -> /data/home) the scan root is
// resolved, and the home Trash must still be recognised and skipped.
func TestTrashIsSkippedUnderSymlinkedHome(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "data", "me")
	data := content('l', 20<<10)
	put(t, real, ".local/share/Trash/files/photo.jpg", data, 400*24*time.Hour)
	put(t, real, "Pictures/photo.jpg", data, 0)
	home := filepath.Join(base, "me")
	require.NoError(t, os.Symlink(real, home))

	rep, err := Find(context.Background(), Deps{Identity: platform.Identity{Home: home}}, Options{MinSize: 1})
	require.NoError(t, err)
	assert.Equal(t, real, rep.Dir)
	assert.Empty(t, rep.Groups)

	// Scanning a folder that holds other users' homes skips their Trash too.
	other := filepath.Join(base, "data", "other")
	put(t, other, ".local/share/Trash/files/photo.jpg", data, 400*24*time.Hour)
	rep, err = Find(context.Background(), Deps{Identity: platform.Identity{Home: home}}, Options{Dir: filepath.Join(base, "data"), MinSize: 1})
	require.NoError(t, err)
	assert.Empty(t, rep.Groups)
	assert.Equal(t, int64(1), rep.Scanned)
}

func TestHashFileStopsOnCancel(t *testing.T) {
	p := put(t, t.TempDir(), "big", content('c', 3<<20), 0)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := hashFile(ctx, p, -1, 3<<20, fileKey{})
	assert.ErrorIs(t, err, context.Canceled)

	sum, err := hashFile(context.Background(), p, -1, 3<<20, fileKey{})
	require.NoError(t, err)
	assert.Len(t, sum, 64)
}

func TestPrintableEscapesControlCharacters(t *testing.T) {
	assert.Equal(t, "/home/you/Фото.jpg", Printable("/home/you/Фото.jpg"))
	assert.Equal(t, `/tmp/a\x1b[2Kb\x0a`, Printable("/tmp/a\x1b[2Kb\n"))
	assert.Equal(t, `x\x7f\x9b`, Printable("x\x7f\u009b"))
	assert.Equal(t, `~/a\x1b`, tilde("/home/you", "/home/you/a\x1b"))
}
