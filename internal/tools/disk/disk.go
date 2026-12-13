// Package disk finds what is using space under a directory (`tw disk`): the
// largest subdirectories, known space hogs (node_modules, build output,
// package caches) and system categories that `tw clean` handles.
//
// Scanning only reads. Deleting goes through PlanDelete and Executor, and
// only ever removes directories that the scan reported.
package disk

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/fsize"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/tools/clean"
)

// DefaultTop is how many entries each list shows when Options.Top is 0.
const DefaultTop = 10

// Deps are what disk inspects and changes. Sizes are measured on the real
// filesystem by fsize; FS is used for deleting (so tests can record it) and
// by the system probes.
type Deps struct {
	FS       platform.FS
	Runner   platform.Runner
	Docker   clean.Docker // nil: docker is not checked
	Identity platform.Identity
	Now      func() time.Time // nil: time.Now
	// Progress, if set, receives each directory as it is scanned (for a
	// spinner). It is called from several goroutines at once.
	Progress func(dir string)
}

func (d Deps) now() time.Time {
	if d.Now == nil {
		return time.Now()
	}
	return d.Now()
}

// Options control Scan.
type Options struct {
	Path      string        // directory to scan; "" = the user's home
	Top       int           // entries per list; 0 = DefaultTop
	MinSize   int64         // hide entries smaller than this (bytes)
	OlderThan time.Duration // only hogs not modified for this long; 0 = all
	// SkipSystem leaves out the docker/journal/apt/snaps probes.
	SkipSystem bool
}

// Entry is a directory and its usage.
type Entry struct {
	Path   string    `json:"path"`
	Bytes  int64     `json:"bytes"`
	Files  int64     `json:"files"`
	Newest time.Time `json:"newest_mtime"`
}

// Hog is a known space hog, e.g. a node_modules or ~/.cache.
type Hog struct {
	Kind string `json:"kind"` // "node_modules", "target", "~/.cache"...
	Entry
	AgeSeconds int64 `json:"age_seconds"` // time since the newest change inside
}

// SystemEntry is a system category that `tw clean` cleans.
type SystemEntry struct {
	Category  string `json:"category"` // apt, journal, snaps, docker
	Bytes     int64  `json:"bytes"`
	Available bool   `json:"available"`        // false: tool missing or docker unreachable
	Detail    string `json:"detail,omitempty"` // why unavailable, or a breakdown
	Hint      string `json:"hint"`             // e.g. "tw clean --only docker"
}

// Report is the result of Scan.
type Report struct {
	Path string `json:"path"`
	// Home is the user's home directory. PlanDelete needs it to refuse
	// deleting the home directory or anything containing it.
	Home       string        `json:"home"`
	TotalBytes int64         `json:"total_bytes"`
	Files      int64         `json:"files"`
	Errors     int64         `json:"errors"` // entries skipped as unreadable
	Largest    []Entry       `json:"largest"`
	Hogs       []Hog         `json:"hogs"`
	HogsCount  int           `json:"hogs_count"` // all matching hogs, before Top
	HogsBytes  int64         `json:"hogs_bytes"`
	System     []SystemEntry `json:"system"`
}

// systemCategories are the clean categories disk reports but never deletes:
// each thing has exactly one delete path, and for these it is `tw clean`.
var systemCategories = []string{clean.CatApt, clean.CatJournal, clean.CatSnaps, clean.CatDocker}

// Scan measures o.Path and finds hogs and system usage. It changes nothing.
func Scan(ctx context.Context, d Deps, o Options) (Report, error) {
	if o.Top <= 0 {
		o.Top = DefaultTop
	}
	// Report paths are cleaned and symlink-resolved, so home must be too:
	// a raw "/home/u/" or a symlinked /home would slip past the checks that
	// refuse deleting the home directory.
	home := ResolveHome(d.Identity.Home)
	root, err := resolveRoot(o.Path, home)
	if err != nil {
		return Report{}, err
	}

	rep := Report{Path: root, Home: home, Largest: []Entry{}, Hogs: []Hog{}, System: []SystemEntry{}}
	now := d.now()
	var (
		mu   sync.Mutex
		hogs []Hog
	)
	addHog := func(kind, path string, r fsize.Result) {
		h := Hog{Kind: kind, Entry: entry(path, r), AgeSeconds: int64(now.Sub(r.Newest).Seconds())}
		mu.Lock()
		hogs = append(hogs, h)
		mu.Unlock()
	}
	match := func(path, name string) bool { return hogKind(home, path, name) != "" }
	found := func(path string, r fsize.Result) { addHog(hogKind(home, path, filepath.Base(path)), path, r) }

	sc := fsize.NewScanner(fsize.Options{Progress: d.Progress})
	rootInfo, err := os.Lstat(root)
	if err != nil {
		return Report{}, err
	}
	rootDev := device(rootInfo)
	rep.TotalBytes = fsize.Allocated(rootInfo) // the root directory itself

	entries, err := os.ReadDir(root)
	if err != nil {
		return Report{}, err
	}
	var dirs []Entry
	for _, e := range entries {
		child := filepath.Join(root, e.Name())
		info, err := os.Lstat(child)
		if err != nil {
			rep.Errors++
			continue
		}
		if device(info) != rootDev {
			continue // a mount point: stay on one filesystem
		}
		var r fsize.Result
		kind := ""
		if info.IsDir() {
			kind = hogKind(home, child, e.Name())
		}
		if kind != "" {
			r, err = sc.Size(ctx, child) // a hog: don't look for hogs inside it
		} else {
			r, err = sc.Find(ctx, child, match, found)
		}
		if ctx.Err() != nil {
			return Report{}, ctx.Err()
		}
		if err != nil {
			rep.Errors++
			continue
		}
		rep.TotalBytes += r.Bytes
		rep.Files += r.Files
		rep.Errors += r.Errors
		if kind != "" {
			addHog(kind, child, r)
		}
		if info.IsDir() {
			dirs = append(dirs, entry(child, r))
		}
	}

	// Largest: immediate subdirectories, biggest first.
	sort.Slice(dirs, func(i, j int) bool { return dirs[i].Bytes > dirs[j].Bytes })
	for _, e := range dirs {
		if e.Bytes >= o.MinSize && len(rep.Largest) < o.Top {
			rep.Largest = append(rep.Largest, e)
		}
	}

	// Hogs: filtered by size and age, biggest first.
	sort.Slice(hogs, func(i, j int) bool { return hogs[i].Bytes > hogs[j].Bytes })
	for _, h := range hogs {
		if h.Bytes < o.MinSize || time.Duration(h.AgeSeconds)*time.Second < o.OlderThan {
			continue
		}
		rep.HogsCount++
		rep.HogsBytes += h.Bytes
		if len(rep.Hogs) < o.Top {
			rep.Hogs = append(rep.Hogs, h)
		}
	}

	if !o.SkipSystem {
		sys, err := systemUsage(ctx, d)
		if err != nil {
			return Report{}, err
		}
		rep.System = sys
	}
	return rep, nil
}

// ResolveHome cleans home and resolves symlinks in it ("" stays "").
func ResolveHome(home string) string {
	if home == "" {
		return ""
	}
	home = filepath.Clean(home)
	if resolved, err := filepath.EvalSymlinks(home); err == nil {
		return resolved
	}
	return home
}

// resolveRoot turns the requested path into a clean absolute directory.
// Symlinks in the path itself are followed (like `du -H`): `tw disk ~/code`
// should measure the code even if ~/code is a link. Links found inside are
// never followed.
func resolveRoot(path, home string) (string, error) {
	if path == "" {
		path = home
	}
	if path == "" {
		return "", apperr.Usage("no path given and home directory unknown")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if errors.Is(err, os.ErrNotExist) {
		return "", apperr.Usage("%s does not exist", path)
	}
	if err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", apperr.Usage("%s is not a directory", path)
	}
	return resolved, nil
}

// systemUsage asks the clean package's probes (all read-only) for the size
// of each system category.
func systemUsage(ctx context.Context, d Deps) ([]SystemEntry, error) {
	res, err := clean.Build(ctx, clean.Deps{
		FS: d.FS, Runner: d.Runner, Docker: d.Docker, Identity: d.Identity, Now: d.Now,
	}, clean.Options{Only: systemCategories, DockerVolumes: true})
	if err != nil {
		return nil, err
	}
	out := make([]SystemEntry, 0, len(res.Categories))
	for _, c := range res.Categories {
		e := SystemEntry{
			Category:  c.Name,
			Bytes:     c.Bytes,
			Available: c.Skipped == "",
			Detail:    c.Detail,
			Hint:      "tw clean --only " + c.Name,
		}
		if c.Skipped != "" {
			e.Detail = c.Skipped
		}
		out = append(out, e)
	}
	return out, nil
}

func entry(path string, r fsize.Result) Entry {
	return Entry{Path: path, Bytes: r.Bytes, Files: r.Files, Newest: r.Newest}
}

// device returns the filesystem id of a FileInfo from os.Lstat.
func device(info os.FileInfo) uint64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return st.Dev
	}
	return 0
}

// --- hog detection ---------------------------------------------------------

// nameHogs are directory names that are hogs wherever they appear.
var nameHogs = map[string]bool{
	"node_modules": true, ".next": true, ".nuxt": true, "dist": true,
	"target": true, "__pycache__": true, ".venv": true,
}

// hogMarkers: "dist" and "target" are common words, so they count only next
// to a project file that produces them. This avoids offering to delete,
// say, a hand-made "target" folder.
var hogMarkers = map[string][]string{
	"dist":   {"package.json", "pyproject.toml", "setup.py"},
	"target": {"Cargo.toml", "pom.xml", "build.sbt"},
}

// homeHogs are paths under the user's home. Once ~/.cache is found the scan
// does not look inside it, so ~/.cache/go-build shows up on its own only
// when scanning ~/.cache itself.
var homeHogs = []string{".cache", ".npm", ".pnpm-store", ".yarn", ".cache/go-build"}

// hogKind returns the hog kind of a directory, or "" if it is not one.
func hogKind(home, path, name string) string {
	if home != "" {
		for _, rel := range homeHogs {
			if path == filepath.Join(home, rel) {
				return "~/" + rel
			}
		}
	}
	if !nameHogs[name] {
		return ""
	}
	if markers, ok := hogMarkers[name]; ok {
		for _, m := range markers {
			if _, err := os.Lstat(filepath.Join(filepath.Dir(path), m)); err == nil {
				return name
			}
		}
		return ""
	}
	return name
}

// tilde shortens a path under home for display.
func tilde(home, p string) string {
	if home != "" && (p == home || strings.HasPrefix(p, home+"/")) {
		return "~" + strings.TrimPrefix(p, home)
	}
	return p
}
