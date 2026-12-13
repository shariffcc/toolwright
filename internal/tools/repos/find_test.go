package repos

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/platform"
)

// mkdirs creates directories (and parents) under root.
func mkdirs(t *testing.T, root string, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		require.NoError(t, os.MkdirAll(filepath.Join(root, d), 0o750))
	}
}

func TestFind(t *testing.T) {
	root := t.TempDir()
	mkdirs(t, root,
		"app/.git",                   // repo
		"app/sub/.git",               // nested inside a repo: not reported
		"org/lib/.git",               // repo two levels down
		"web/node_modules/pkg/.git",  // skipped dir
		"go/vendor/dep/.git",         // skipped dir
		".hidden/secret/.git",        // hidden dir skipped
		"deep/a/b/c/d/too-deep/.git", // below max depth
		"plain/nothing-here",         // not a repo
		"elsewhere/target/.git",      // reached via symlink below, and directly
	)
	// A worktree/submodule has a .git *file*.
	mkdirs(t, root, "worktree")
	require.NoError(t, os.WriteFile(filepath.Join(root, "worktree/.git"), []byte("gitdir: /x\n"), 0o600))
	// A symlink to a repo must not be followed (it would be found twice, or
	// loop forever if it pointed upwards).
	require.NoError(t, os.Symlink(filepath.Join(root, "elsewhere/target"), filepath.Join(root, "link")))
	require.NoError(t, os.Symlink(root, filepath.Join(root, "plain/loop")))

	repos, warnings, err := Find(context.Background(), platform.OSFS{}, []string{root}, 0)
	require.NoError(t, err)
	assert.Empty(t, warnings)
	assert.Equal(t, []string{
		filepath.Join(root, "app"),
		filepath.Join(root, "elsewhere/target"),
		filepath.Join(root, "org/lib"),
		filepath.Join(root, "worktree"),
	}, repos)
}

func TestFindMaxDepthAndDedupe(t *testing.T) {
	root := t.TempDir()
	mkdirs(t, root, "a/b/repo/.git")

	repos, _, err := Find(context.Background(), platform.OSFS{}, []string{root}, 2)
	require.NoError(t, err)
	assert.Empty(t, repos, "repo is 3 levels down, limit is 2")

	// Overlapping roots (and a trailing slash) report the repo once.
	repos, _, err = Find(context.Background(), platform.OSFS{}, []string{root, filepath.Join(root, "a") + "/"}, 0)
	require.NoError(t, err)
	assert.Equal(t, []string{filepath.Join(root, "a/b/repo")}, repos)
}

func TestFindRootIsRepo(t *testing.T) {
	root := t.TempDir()
	mkdirs(t, root, ".git")
	repos, _, err := Find(context.Background(), platform.OSFS{}, []string{root}, 0)
	require.NoError(t, err)
	assert.Equal(t, []string{root}, repos)
}

func TestFindMissingRootIsWarning(t *testing.T) {
	root := t.TempDir()
	mkdirs(t, root, "ok/.git")
	file := filepath.Join(root, "file")
	require.NoError(t, os.WriteFile(file, nil, 0o600))

	repos, warnings, err := Find(context.Background(), platform.OSFS{},
		[]string{filepath.Join(root, "missing"), file, root}, 0)
	require.NoError(t, err)
	assert.Equal(t, []string{filepath.Join(root, "ok")}, repos)
	require.Len(t, warnings, 2)
	assert.Contains(t, warnings[0], "does not exist")
	assert.Contains(t, warnings[1], "not a directory")
}

func TestFindCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err := Find(ctx, platform.OSFS{}, []string{t.TempDir()}, 0)
	require.ErrorIs(t, err, context.Canceled)
}
