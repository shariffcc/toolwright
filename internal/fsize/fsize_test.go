package fsize

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// write creates a file with n bytes of non-zero data (so it is not sparse).
func write(t *testing.T, path string, n int) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	data := make([]byte, n)
	for i := range data {
		data[i] = 'x'
	}
	require.NoError(t, os.WriteFile(path, data, 0o644))
}

// blocks returns what fsize should count for path (its own allocation).
func blocks(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Lstat(path)
	require.NoError(t, err)
	return Allocated(info)
}

func TestSizeCountsAllocatedBlocksLikeDu(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "a.bin"), 100_000)
	write(t, filepath.Join(root, "sub", "b.bin"), 50_000)

	want := blocks(t, root) + blocks(t, filepath.Join(root, "sub")) +
		blocks(t, filepath.Join(root, "a.bin")) + blocks(t, filepath.Join(root, "sub", "b.bin"))

	r, err := Size(context.Background(), root, Options{})
	require.NoError(t, err)
	assert.Equal(t, want, r.Bytes)
	assert.Equal(t, int64(2), r.Files)
	assert.Equal(t, int64(2), r.Dirs)
	assert.Zero(t, r.Errors)
	assert.GreaterOrEqual(t, r.Bytes, int64(150_000), "allocation is at least the data written")
}

func TestHardLinksCountedOnce(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "one", "big"), 200_000)
	require.NoError(t, os.MkdirAll(filepath.Join(root, "two"), 0o755))
	require.NoError(t, os.Link(filepath.Join(root, "one", "big"), filepath.Join(root, "two", "big")))
	file := blocks(t, filepath.Join(root, "one", "big"))

	r, err := Size(context.Background(), root, Options{})
	require.NoError(t, err)
	dirs := blocks(t, root) + blocks(t, filepath.Join(root, "one")) + blocks(t, filepath.Join(root, "two"))
	assert.Equal(t, dirs+file, r.Bytes, "the linked file must be counted once")
	assert.Equal(t, int64(2), r.Files, "both names are still files")

	// A shared Scanner also dedups across separate trees.
	s := NewScanner(Options{})
	a, err := s.Size(context.Background(), filepath.Join(root, "one"))
	require.NoError(t, err)
	b, err := s.Size(context.Background(), filepath.Join(root, "two"))
	require.NoError(t, err)
	assert.Equal(t, dirs-blocks(t, root)+file, a.Bytes+b.Bytes)
}

func TestSymlinksAreNotFollowed(t *testing.T) {
	outside := t.TempDir()
	write(t, filepath.Join(outside, "huge"), 500_000)

	root := t.TempDir()
	require.NoError(t, os.Symlink(outside, filepath.Join(root, "link-to-dir")))
	require.NoError(t, os.Symlink(filepath.Join(outside, "huge"), filepath.Join(root, "link-to-file")))

	r, err := Size(context.Background(), root, Options{})
	require.NoError(t, err)
	assert.Less(t, r.Bytes, int64(100_000), "the 500 KB behind the links must not be counted")
	assert.Equal(t, int64(2), r.Files, "the links themselves are entries")
}

func TestPermissionErrorsAreCountedNotFatal(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read everything")
	}
	root := t.TempDir()
	write(t, filepath.Join(root, "ok"), 10)
	locked := filepath.Join(root, "locked")
	write(t, filepath.Join(locked, "secret"), 10)
	require.NoError(t, os.Chmod(locked, 0o000))
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) }) // so TempDir can be removed

	r, err := Size(context.Background(), root, Options{})
	require.NoError(t, err)
	assert.Equal(t, int64(1), r.Errors)
	assert.Equal(t, int64(1), r.Files, "the readable file is still counted")
}

func TestNewestMtime(t *testing.T) {
	root := t.TempDir()
	old := time.Now().Add(-48 * time.Hour).Truncate(time.Second)
	recent := time.Now().Add(-time.Hour).Truncate(time.Second)
	write(t, filepath.Join(root, "d", "old"), 1)
	write(t, filepath.Join(root, "d", "recent"), 1)
	for _, p := range []string{filepath.Join(root, "d", "old"), filepath.Join(root, "d"), root} {
		require.NoError(t, os.Chtimes(p, old, old))
	}
	require.NoError(t, os.Chtimes(filepath.Join(root, "d", "recent"), recent, recent))

	r, err := Size(context.Background(), root, Options{})
	require.NoError(t, err)
	assert.True(t, r.Newest.Equal(recent), "got %v want %v", r.Newest, recent)
}

func TestFindReportsMatchesWithoutDescending(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "app", "node_modules", "react", "index.js"), 30_000)
	write(t, filepath.Join(root, "app", "node_modules", "x", "node_modules", "y.js"), 30_000)
	write(t, filepath.Join(root, "app", "src", "main.js"), 1_000)
	write(t, filepath.Join(root, "lib", "node_modules", "z.js"), 1_000)

	var (
		mu    sync.Mutex
		found = map[string]Result{}
	)
	match := func(_, name string) bool { return name == "node_modules" }
	total, err := NewScanner(Options{Workers: 2}).Find(context.Background(), root, match, func(p string, r Result) {
		mu.Lock()
		defer mu.Unlock()
		found[p] = r
	})
	require.NoError(t, err)

	require.Len(t, found, 2, "the nested node_modules belongs to the outer one")
	outer := found[filepath.Join(root, "app", "node_modules")]
	assert.Equal(t, int64(2), outer.Files)
	assert.GreaterOrEqual(t, outer.Bytes, int64(60_000))
	assert.Contains(t, found, filepath.Join(root, "lib", "node_modules"))

	plain, err := Size(context.Background(), root, Options{})
	require.NoError(t, err)
	assert.Equal(t, plain.Bytes, total.Bytes, "matched dirs still count in the total")
}

func TestManyDirsWithOneWorkerDoesNotDeadlock(t *testing.T) {
	root := t.TempDir()
	for i := range 20 {
		write(t, filepath.Join(root, "a", string(rune('a'+i)), "b", "c", "f"), 10)
	}
	var mu sync.Mutex
	var seen []string
	r, err := Size(context.Background(), root, Options{Workers: 1, Progress: func(d string) {
		mu.Lock()
		seen = append(seen, d)
		mu.Unlock()
	}})
	require.NoError(t, err)
	assert.Equal(t, int64(20), r.Files)
	assert.Len(t, seen, int(r.Dirs), "progress is reported once per directory")
}

func TestCancelledContext(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "f"), 10)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Size(ctx, root, Options{})
	assert.ErrorIs(t, err, context.Canceled)
}

func TestMissingRoot(t *testing.T) {
	_, err := Size(context.Background(), filepath.Join(t.TempDir(), "nope"), Options{})
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestAllocatedUsesBlocks(t *testing.T) {
	info, err := os.Lstat(t.TempDir())
	require.NoError(t, err)
	st := info.Sys().(*syscall.Stat_t)
	assert.Equal(t, st.Blocks*512, Allocated(info))
}

// Note: the "never cross a mount point" rule (st_dev comparison) cannot be
// tested without creating a mount, which needs root; it is exercised only by
// real use.
