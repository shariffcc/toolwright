package repos

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"github.com/shariffcc/toolwright/internal/platform"
)

// DefaultMaxDepth is how many directory levels below a root Find descends
// when the caller passes 0. Projects usually live at ~/code/<org>/<repo>, so
// 4 levels is plenty and keeps a scan of a big home directory fast.
const DefaultMaxDepth = 4

// skipDirs are never descended into: they are huge and never hold the
// user's own repositories (only vendored copies).
var skipDirs = map[string]bool{
	"node_modules": true,
	"vendor":       true,
}

// Find walks each root and returns the absolute paths of git repositories
// under it, deduplicated and sorted. A directory is a repository if it
// contains a ".git" directory, or a ".git" file (worktrees and submodules
// use a file that points elsewhere).
//
// Find does not descend into a repository it found, skips symlinks (so a
// link loop can't make it run forever), hidden directories, node_modules
// and vendor. A missing or unreadable root is reported in warnings, not as
// an error: one stale entry in the config should not break the scan. The
// error is only non-nil when ctx is cancelled.
//
// Relative roots are resolved against the current directory; "~" must
// already be expanded by the caller (platform.Identity.ExpandHome).
func Find(ctx context.Context, fsys platform.FS, roots []string, maxDepth int) (repos, warnings []string, err error) {
	if maxDepth <= 0 {
		maxDepth = DefaultMaxDepth
	}
	seen := map[string]bool{}
	for _, root := range roots {
		// Abs also cleans the path. Absolute paths keep Repo.Path, plan
		// targets and dedupe consistent when the user passes "." or "../x".
		abs, absErr := filepath.Abs(root)
		if absErr != nil {
			warnings = append(warnings, "cannot resolve project root "+root+": "+absErr.Error())
			continue
		}
		root = abs
		// Stat (not Lstat) for the root itself: if the user configured a
		// symlink as a project root, they mean the directory it points to.
		info, statErr := fsys.Stat(root)
		switch {
		case errors.Is(statErr, fs.ErrNotExist):
			warnings = append(warnings, "project root "+root+" does not exist")
			continue
		case statErr != nil:
			warnings = append(warnings, "cannot read project root "+root+": "+statErr.Error())
			continue
		case !info.IsDir():
			warnings = append(warnings, "project root "+root+" is not a directory")
			continue
		}
		if err := walk(ctx, fsys, root, 0, maxDepth, seen); err != nil {
			return nil, warnings, err
		}
	}

	repos = make([]string, 0, len(seen))
	for p := range seen {
		repos = append(repos, p)
	}
	slices.Sort(repos)
	return repos, warnings, nil
}

// walk visits dir (at the given depth below its root) and recurses into
// its subdirectories. Results go into found, a set keyed by path.
func walk(ctx context.Context, fsys platform.FS, dir string, depth, maxDepth int, found map[string]bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if isRepo(fsys, dir) {
		found[dir] = true
		return nil // a repo's subfolders belong to it, not to a new repo
	}
	if depth >= maxDepth {
		return nil
	}
	entries, err := fsys.ReadDir(dir)
	if err != nil {
		// Unreadable subdirectories (permissions, lost+found...) are not
		// interesting enough to warn about; just skip them.
		return nil
	}
	for _, e := range entries {
		name := e.Name()
		// e.IsDir() is false for a symlink, even one pointing at a
		// directory, because ReadDir does not follow links. That is
		// exactly what we want: symlinks are skipped.
		if !e.IsDir() || strings.HasPrefix(name, ".") || skipDirs[name] {
			continue
		}
		if err := walk(ctx, fsys, filepath.Join(dir, name), depth+1, maxDepth, found); err != nil {
			return err
		}
	}
	return nil
}

// isRepo reports whether dir has a .git directory or a .git file. Lstat is
// used so a symlinked .git is not trusted.
func isRepo(fsys platform.FS, dir string) bool {
	info, err := fsys.Lstat(filepath.Join(dir, ".git"))
	if err != nil {
		return false
	}
	return info.IsDir() || info.Mode().IsRegular()
}
