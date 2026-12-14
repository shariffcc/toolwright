package clean

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/units"
)

// ID prefixes of user-scope items (paths under the user's home or project
// roots; under sudo, Identity.Home is already SUDO_USER's home).
const (
	nodeModulesIDPrefix = "clean.node-modules."
	cacheIDPrefix       = "clean.cache."
)

// --- node_modules ----------------------------------------------------------

// nodeModulesMarkers are files package managers rewrite on every install;
// their mtime (with the dir's own) says when node_modules was last used.
var nodeModulesMarkers = []string{".package-lock.json", ".modules.yaml", ".yarn-integrity"}

// projectRoots expands "~/" in the configured roots and resolves symlinks
// in them (a root like ~/code -> /mnt/data/code is common; only the root is
// followed, never links found inside it). Missing roots are kept as-is so
// the walk can report them.
func (d Deps) projectRoots(roots []string) []string {
	out := make([]string, 0, len(roots))
	for _, r := range roots {
		if r = strings.TrimSpace(r); r == "" {
			continue
		}
		r = filepath.Clean(d.Identity.ExpandHome(r))
		if resolved, err := filepath.EvalSymlinks(r); err == nil {
			r = resolved
		}
		out = append(out, r)
	}
	return out
}

// nodeModules plans deletion of node_modules dirs under the project roots
// that have not been touched for NodeModulesOlderThan.
func (b *builder) nodeModules(ctx context.Context) planned {
	roots := b.d.projectRoots(b.o.ProjectRoots)
	if len(roots) == 0 {
		return skipped(CatNodeModules, "no project roots configured (general.project_roots)")
	}
	var (
		actions  []confirm.Action
		warnings []string
	)
	now := b.d.now()
	for _, root := range roots {
		found, err := findNodeModules(ctx, root)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("node_modules: cannot read project root %s: %v", root, err))
			continue
		}
		for _, nm := range found {
			age := now.Sub(b.lastUsed(nm))
			if age < b.o.NodeModulesOlderThan {
				continue
			}
			r, err := b.scanner.Size(ctx, nm)
			if err != nil {
				continue // vanished or unreadable since the walk
			}
			actions = append(actions, confirm.Action{
				ID:          b.uniqueID(confirm.ID("clean", "node-modules", nm), nm),
				Kind:        confirm.KindDelete,
				Target:      nm,
				Description: fmt.Sprintf("Delete %s (not used for %s)", b.d.tilde(nm), units.FormatAge(age)),
				Bytes:       r.Bytes,
			})
		}
	}
	p := newPlanned(CatNodeModules, actions)
	p.warnings = warnings
	return p
}

// lastUsed is the newest mtime of the node_modules dir and its markers.
func (b *builder) lastUsed(nm string) time.Time { return lastUsed(b.d.FS, nm) }

func lastUsed(fsys platform.FS, nm string) time.Time {
	var newest time.Time
	for _, name := range append([]string{""}, nodeModulesMarkers...) {
		if info, err := fsys.Lstat(filepath.Join(nm, name)); err == nil && info.ModTime().After(newest) {
			newest = info.ModTime()
		}
	}
	return newest
}

// findNodeModules walks root (on the real filesystem, like fsize) and
// returns every node_modules dir, without descending into them, into .git,
// through symlinks (WalkDir never follows them) or into other filesystems.
func findNodeModules(ctx context.Context, root string) ([]string, error) {
	rootDev, err := deviceOf(root)
	if err != nil {
		return nil, err
	}
	var found []string
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err != nil || !d.IsDir() {
			return nil // unreadable dir or plain file: skip it
		}
		switch d.Name() {
		case "node_modules":
			if path != root {
				found = append(found, path)
				return filepath.SkipDir
			}
		case ".git":
			return filepath.SkipDir // can be huge, never contains node_modules
		}
		// Hidden dirs below the root hold tools, not projects: ~/.nvm (npm
		// itself lives in a node_modules there), ~/.vscode/extensions,
		// ~/.local/share... Deleting those would break the tools.
		if path != root && strings.HasPrefix(d.Name(), ".") {
			return filepath.SkipDir
		}
		if dev, err := deviceOf(path); err != nil || dev != rootDev {
			return filepath.SkipDir // a mount point: stay on one filesystem
		}
		return nil
	})
	sort.Strings(found)
	return found, err
}

// deviceOf returns the filesystem device id of path (not following symlinks).
func deviceOf(path string) (uint64, error) {
	var st syscall.Stat_t
	if err := syscall.Lstat(path, &st); err != nil {
		return 0, &fs.PathError{Op: "lstat", Path: path, Err: err}
	}
	return st.Dev, nil
}

// --- user caches -----------------------------------------------------------

// userCache is a package-manager cache that is safe to delete: the tool
// downloads or rebuilds whatever it needs again.
type userCache struct {
	name  string // used in the action ID: clean.cache.<name>
	rel   string // path under the user's home
	label string
}

var userCaches = []userCache{
	{"npm", ".npm/_cacache", "npm cache"},
	{"pnpm", ".cache/pnpm", "pnpm cache"},
	{"pnpm-store", ".local/share/pnpm/store", "pnpm store"},
	{"yarn", ".cache/yarn", "yarn cache"},
	{"go-build", ".cache/go-build", "Go build cache"},
	{"pip", ".cache/pip", "pip cache"},
	// v1.2: desktop thumbnails; file managers recreate them when needed.
	{"thumbnails", ".cache/thumbnails", "thumbnail cache"},
}

// cachePaths maps each cache's action ID to its path under home.
func cachePaths(home string) map[string]string {
	m := make(map[string]string, len(userCaches))
	for _, c := range userCaches {
		m[cacheIDPrefix+c.name] = filepath.Join(home, c.rel)
	}
	return m
}

// caches plans one deletion per cache dir that exists.
func (b *builder) caches(ctx context.Context) planned {
	home := b.d.Identity.Home
	if home == "" {
		return skipped(CatCaches, "home directory unknown")
	}
	var actions []confirm.Action
	for _, c := range userCaches {
		path := filepath.Join(home, c.rel)
		info, err := b.d.FS.Lstat(path)
		if err != nil || !info.IsDir() { // missing, or a symlink: leave it alone
			continue
		}
		r, err := b.scanner.Size(ctx, path)
		if err != nil || r.Files == 0 {
			continue
		}
		actions = append(actions, confirm.Action{
			ID:          cacheIDPrefix + c.name,
			Kind:        confirm.KindDelete,
			Target:      path,
			Description: fmt.Sprintf("Delete the %s (%s)", c.label, b.d.tilde(path)),
			Bytes:       r.Bytes,
		})
	}
	return newPlanned(CatCaches, actions)
}
