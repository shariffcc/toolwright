package saved

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStoreRoundTripAndMode(t *testing.T) {
	// t.TempDir is on /tmp, which honours chmod (the repo's filesystem
	// does not).
	path := filepath.Join(t.TempDir(), "toolwright", FileName)
	s := Store{Path: path}

	got, err := s.Load()
	require.NoError(t, err)
	assert.Empty(t, got, "a missing file is an empty store")

	when := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	in := []Entry{
		{Name: "deploy", Command: `ssh {host} 'cd app && git pull'`, Description: "pull on a host", Created: when, Updated: when},
		{Name: "a-first", Command: "echo \"multi\nline\"", Created: when, Updated: when},
	}
	require.NoError(t, s.Save(in))

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	dirInfo, err := os.Stat(filepath.Dir(path))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), dirInfo.Mode().Perm())

	got, err = s.Load()
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, "a-first", got[0].Name, "sorted by name")
	assert.Equal(t, in[1].Command, got[0].Command)
	assert.Equal(t, in[0].Command, got[1].Command)
	assert.Equal(t, "pull on a host", got[1].Description)
	assert.True(t, when.Equal(got[1].Created))

	e, ok := Find(got, "deploy")
	assert.True(t, ok)
	assert.Equal(t, "deploy", e.Name)
	_, ok = Find(got, "nope")
	assert.False(t, ok)
}

// TestSaveIsAtomic proves the old file is replaced by rename, not
// rewritten in place: a hard link to the old file keeps the old bytes, and
// no temp file is left behind.
func TestSaveIsAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	s := Store{Path: path}
	require.NoError(t, s.Save([]Entry{{Name: "a", Command: "echo old"}}))
	old, err := os.ReadFile(path)
	require.NoError(t, err)

	link := filepath.Join(dir, "old-link")
	require.NoError(t, os.Link(path, link))
	before, err := os.Stat(path)
	require.NoError(t, err)

	require.NoError(t, s.Save([]Entry{{Name: "a", Command: "echo new"}}))

	kept, err := os.ReadFile(link)
	require.NoError(t, err)
	assert.Equal(t, old, kept, "the old inode was not truncated or rewritten")
	after, err := os.Stat(path)
	require.NoError(t, err)
	assert.False(t, os.SameFile(before, after), "the new file is a new inode")
	assert.Equal(t, os.FileMode(0o600), after.Mode().Perm())

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	assert.ElementsMatch(t, []string{FileName, "old-link"}, names, "no temp file left")
}

func TestSaveFailureLeavesOldFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	s := Store{Path: path}
	require.NoError(t, s.Save([]Entry{{Name: "a", Command: "echo old"}}))
	old, err := os.ReadFile(path)
	require.NoError(t, err)

	// A read-only directory: the temp file cannot be created.
	require.NoError(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	require.Error(t, s.Save([]Entry{{Name: "a", Command: "echo new"}}))

	now, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, old, now)
}

func TestLoadRejectsBrokenFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	require.NoError(t, os.WriteFile(path, []byte("[commands.x\n"), 0o600))
	_, err := Store{Path: path}.Load()
	require.Error(t, err)
	assert.Contains(t, err.Error(), path)
}

// TestSaveCreatesOwnedDirs: under sudo the new directories are given to the
// user. Here the owner is the test's own user, which needs no privileges
// and still runs the chown path.
func TestSaveCreatesOwnedDirs(t *testing.T) {
	base := t.TempDir()
	path := filepath.Join(base, "a", "b", FileName)
	s := Store{Path: path, Owner: &Owner{UID: os.Getuid(), GID: os.Getgid()}}
	require.NoError(t, s.Save([]Entry{{Name: "x", Command: "ls"}}))
	for _, d := range []string{filepath.Join(base, "a"), filepath.Join(base, "a", "b")} {
		info, err := os.Stat(d)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o700), info.Mode().Perm(), d)
	}
	assert.FileExists(t, path)
}
