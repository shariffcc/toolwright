// Package dupes finds duplicate files under a directory (`tw dupes`).
//
// Files are grouped by size, then by a SHA-256 of their first 64 KiB, then
// by a SHA-256 of the whole file, so most files are never read in full.
// The scan follows the same rules as `tw disk`: it stays on one filesystem,
// never follows symlinks, and counts hard links to the same file once.
//
// Find only reads. Deleting goes through PlanDelete (every extra copy is an
// opt-in action) and Executor, which hashes again before each delete.
package dupes

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/fsize"
	"github.com/shariffcc/toolwright/internal/platform"
)

// PartialSize is how much of each file the first hash reads.
const PartialSize = 64 << 10

// KeepRule says which copy of a group is kept; Group.Files[0] is that copy.
const KeepRule = "oldest modification time, then shortest path, then alphabetical"

// skipDirs are never descended into: version control internals and
// dependency trees are full of identical files that must stay where they are.
var skipDirs = map[string]bool{".git": true, "node_modules": true}

// homeTrashSuffix ends the path of anyone's home Trash.
const homeTrashSuffix = "/.local/share/Trash"

// isTrash reports whether a directory is a Trash folder: a home Trash
// (<any home>/.local/share/Trash, so `sudo tw dupes /home` skips every
// user's), the given homeTrash (the user's own, with symlinks resolved), or
// a per-drive .Trash / .Trash-<uid>. Trashed files keep their old mtime, so
// the keep rule would often keep the trashed copy and offer the live one
// for deletion; then emptying the Trash (tw clean --only trash) would remove
// the last copy. So the Trash is never scanned.
func isTrash(path, name, homeTrash string) bool {
	if name == ".Trash" || strings.HasPrefix(name, ".Trash-") {
		return true
	}
	return strings.HasSuffix(path, homeTrashSuffix) || (homeTrash != "" && path == homeTrash)
}

// resolvedHomeTrash is the user's Trash path with symlinks resolved, so it
// compares equal to paths below a resolved scan root (when /home is a link,
// for example). "" when there is no home.
func resolvedHomeTrash(home string) string {
	if home == "" {
		return ""
	}
	p := filepath.Join(home, ".local", "share", "Trash")
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	// No Trash yet: resolve the home itself.
	if resolved, err := filepath.EvalSymlinks(home); err == nil {
		return filepath.Join(resolved, ".local", "share", "Trash")
	}
	return p
}

// Deps are what dupes needs from the machine. Files are read directly
// (os.Open with O_NOFOLLOW), not through platform.FS: hashing needs the
// raw file and its inode, which only the OS provides. Tests use temp dirs.
type Deps struct {
	Identity platform.Identity // Home is the default directory
}

// Options control Find.
type Options struct {
	Dir     string // directory to scan; "" = the user's home
	MinSize int64  // ignore files smaller than this; empty files are always ignored
	// Workers caps how many files are hashed at once. 0 = number of CPUs
	// (at least 2, at most 8).
	Workers int
	// Progress, if set, receives each directory as it is entered.
	Progress func(dir string)
}

// File is one copy in a group.
type File struct {
	Path    string    `json:"path"`
	ModTime time.Time `json:"mtime"`
	Keep    bool      `json:"keep"` // true for the copy the keep rule picks

	dev, ino uint64 // identity at scan time (not part of the JSON)
}

// Group is a set of files with identical content.
type Group struct {
	Size   int64  `json:"size"`   // bytes per copy
	SHA256 string `json:"sha256"` // of the whole file
	// Wasted is the space the extra copies take: Size × (copies − 1).
	Wasted int64  `json:"wasted_bytes"`
	Files  []File `json:"files"` // Files[0] is the copy to keep
}

// Report is the result of Find.
type Report struct {
	Dir         string  `json:"dir"`
	Home        string  `json:"home"`
	MinSize     int64   `json:"min_size"`
	KeepRule    string  `json:"keep_rule"`
	Groups      []Group `json:"groups"` // most wasted space first
	Scanned     int64   `json:"files_scanned"`
	Duplicates  int     `json:"duplicate_files"` // extra copies, keepers not counted
	WastedBytes int64   `json:"wasted_bytes"`
	Errors      int64   `json:"errors"` // entries skipped because they could not be read
}

// candidate is a file seen during the walk.
type candidate struct {
	path     string
	size     int64
	mtime    time.Time
	dev, ino uint64
	partial  string // hash of the first PartialSize bytes
	full     string // hash of the whole file
	err      error
}

// Find scans the directory and returns the duplicate groups. It changes
// nothing.
func Find(ctx context.Context, d Deps, o Options) (Report, error) {
	root, err := resolveDir(o.Dir, d.Identity.Home)
	if err != nil {
		return Report{}, err
	}
	rep := Report{Dir: root, Home: d.Identity.Home, MinSize: o.MinSize, KeepRule: KeepRule, Groups: []Group{}}

	bySize, err := walk(ctx, root, d.Identity.Home, o, &rep)
	if err != nil {
		return Report{}, err
	}

	// Stage 1: same size. Stage 2: same first 64 KiB.
	var sameSize []*candidate
	for _, list := range bySize {
		if len(list) > 1 {
			sameSize = append(sameSize, list...)
		}
	}
	hashAll(ctx, sameSize, PartialSize, workers(o.Workers), func(c *candidate, sum string) { c.partial = sum })
	if err := ctx.Err(); err != nil {
		return Report{}, err
	}
	partialGroups := groupBy(sameSize, &rep, func(c *candidate) string {
		return fmt.Sprintf("%d:%s", c.size, c.partial)
	})

	// Stage 3: same full hash. Files up to 64 KiB were read whole already.
	var needFull []*candidate
	for _, g := range partialGroups {
		for _, c := range g {
			if c.size <= PartialSize {
				c.full = c.partial
			} else {
				needFull = append(needFull, c)
			}
		}
	}
	hashAll(ctx, needFull, -1, workers(o.Workers), func(c *candidate, sum string) { c.full = sum })
	if err := ctx.Err(); err != nil {
		return Report{}, err
	}
	var all []*candidate
	for _, g := range partialGroups {
		all = append(all, g...)
	}
	for _, g := range groupBy(all, &rep, func(c *candidate) string { return fmt.Sprintf("%d:%s", c.size, c.full) }) {
		rep.Groups = append(rep.Groups, newGroup(g))
	}

	sort.Slice(rep.Groups, func(i, j int) bool {
		a, b := rep.Groups[i], rep.Groups[j]
		if a.Wasted != b.Wasted {
			return a.Wasted > b.Wasted
		}
		return a.Files[0].Path < b.Files[0].Path
	})
	for _, g := range rep.Groups {
		rep.Duplicates += len(g.Files) - 1
		rep.WastedBytes += g.Wasted
	}
	return rep, nil
}

// resolveDir turns the requested path into a clean absolute directory.
// Symlinks in the path itself are followed (`tw dupes ~/photos` works when
// ~/photos is a link); links found inside are never followed.
func resolveDir(dir, home string) (string, error) {
	if dir == "" {
		dir = home
	}
	if dir == "" {
		return "", apperr.Usage("no directory given and home directory unknown")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if errors.Is(err, fs.ErrNotExist) {
		return "", apperr.Usage("%s does not exist", dir)
	}
	if err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", apperr.Usage("%s is not a directory", dir)
	}
	return resolved, nil
}

// fileKey identifies a file on disk; hard links share it.
type fileKey struct{ dev, ino uint64 }

// walk lists the regular files of at least MinSize bytes under root, by
// size. filepath.WalkDir never follows symlinks; directories on another
// filesystem (mount points) are skipped like `du -x`. home locates the
// Trash, which is skipped (see isTrash).
//
// A bind mount shows the same device id as the filesystem it comes from, so
// the device check alone would walk into it and offer files from outside
// the requested folder. Mount points listed in /proc/self/mountinfo below
// root are skipped as well.
func walk(ctx context.Context, root, home string, o Options, rep *Report) (map[int64][]*candidate, error) {
	homeTrash := resolvedHomeTrash(home)
	mounts := map[string]bool{}
	if list, err := fsize.MountsUnder(root); err == nil { // no /proc: the device check still applies
		for _, m := range list {
			if m != root {
				mounts[m] = true
			}
		}
	}
	rootInfo, err := os.Lstat(root)
	if err != nil {
		return nil, err
	}
	rootDev := devIno(rootInfo).dev
	minSize := max(o.MinSize, 1) // empty files are never duplicates worth reporting
	seen := map[fileKey]bool{}
	bySize := map[int64][]*candidate{}

	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err != nil {
			if path == root {
				return err
			}
			rep.Errors++ // unreadable entry: skip it, don't fail
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if path != root && (skipDirs[d.Name()] || isTrash(path, d.Name(), homeTrash) || mounts[path]) {
				return filepath.SkipDir
			}
			info, err := d.Info()
			if err != nil || devIno(info).dev != rootDev {
				return filepath.SkipDir // another filesystem mounted here
			}
			if o.Progress != nil {
				o.Progress(path)
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil // symlinks, sockets, devices, pipes
		}
		info, err := d.Info() // Lstat, from WalkDir
		if err != nil {
			rep.Errors++
			return nil
		}
		k := devIno(info)
		if info.Size() < minSize || k.dev != rootDev {
			return nil
		}
		// A hard link to a file already seen is the same data, not a copy.
		if seen[k] {
			return nil
		}
		seen[k] = true
		rep.Scanned++
		bySize[info.Size()] = append(bySize[info.Size()], &candidate{
			path: path, size: info.Size(), mtime: info.ModTime(), dev: k.dev, ino: k.ino,
		})
		return nil
	})
	return bySize, err
}

func devIno(info fs.FileInfo) fileKey {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return fileKey{dev: st.Dev, ino: st.Ino}
	}
	return fileKey{}
}

func workers(n int) int {
	if n > 0 {
		return n
	}
	return min(max(runtime.NumCPU(), 2), 8)
}

// hashAll hashes files with at most n at a time. limit < 0 hashes whole
// files. A file that fails (vanished, changed size, unreadable) gets err
// set and drops out of the grouping.
func hashAll(ctx context.Context, files []*candidate, limit int64, n int, set func(*candidate, string)) {
	// A buffered channel works as a semaphore: sending takes one of n slots
	// and blocks while all are taken; receiving frees a slot.
	slots := make(chan struct{}, n)
	var wg sync.WaitGroup
	for _, c := range files {
		if ctx.Err() != nil {
			break
		}
		slots <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			sum, err := hashFile(ctx, c.path, limit, c.size, fileKey{c.dev, c.ino})
			if err != nil {
				c.err = err
				return
			}
			set(c, sum)
		}()
	}
	wg.Wait()
}

// groupBy splits files by key, dropping files that failed to hash and
// keys with only one file. Groups come back in a stable order.
func groupBy(files []*candidate, rep *Report, key func(*candidate) string) [][]*candidate {
	m := map[string][]*candidate{}
	for _, c := range files {
		if c.err != nil {
			continue
		}
		m[key(c)] = append(m[key(c)], c)
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out [][]*candidate
	for _, k := range keys {
		if len(m[k]) > 1 {
			out = append(out, m[k])
		}
	}
	// Each stage only gets files that passed the one before, so a failure
	// is counted once.
	for _, c := range files {
		if c.err != nil {
			rep.Errors++
		}
	}
	return out
}

// newGroup orders a group's files by the keep rule and marks the keeper.
func newGroup(list []*candidate) Group {
	files := make([]File, 0, len(list))
	for _, c := range list {
		files = append(files, File{Path: c.path, ModTime: c.mtime, dev: c.dev, ino: c.ino})
	}
	SortByKeepRule(files)
	files[0].Keep = true
	return Group{
		Size:   list[0].size,
		SHA256: list[0].full,
		Wasted: list[0].size * int64(len(files)-1),
		Files:  files,
	}
}

// SortByKeepRule orders files so the copy to keep comes first: oldest
// modification time, then shortest path, then alphabetical.
func SortByKeepRule(files []File) {
	sort.SliceStable(files, func(i, j int) bool {
		a, b := files[i], files[j]
		if !a.ModTime.Equal(b.ModTime) {
			return a.ModTime.Before(b.ModTime)
		}
		if len(a.Path) != len(b.Path) {
			return len(a.Path) < len(b.Path)
		}
		return a.Path < b.Path
	})
}

// errChanged means a file is no longer the one that was scanned.
var errChanged = errors.New("changed since the scan")

// hashFile returns the hex SHA-256 of the first limit bytes of path (the
// whole file if limit < 0). It opens without following symlinks and
// without blocking (a pipe swapped in can't hang it), then checks on the
// open file that it is still a regular file with the expected size and,
// when want is set, the same device and inode. So a file replaced after
// the scan is never read in its place. ctx is checked between chunks, so
// Ctrl-C stops a hash of a huge file quickly.
func hashFile(ctx context.Context, path string, limit, wantSize int64, want fileKey) (string, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() != wantSize {
		return "", errChanged
	}
	if (want != fileKey{}) && devIno(info) != want {
		return "", errChanged
	}
	n := wantSize
	if limit >= 0 && limit < n {
		n = limit
	}
	h := sha256.New()
	buf := make([]byte, hashChunk)
	src := io.LimitReader(f, n)
	var read int64
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		k, err := src.Read(buf)
		h.Write(buf[:k]) // a hash.Hash never returns an error from Write
		read += int64(k)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
	}
	if read != n {
		return "", errChanged // shorter than it said: being written to
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// hashChunk is how much hashFile reads between checks for cancellation.
const hashChunk = 1 << 20

// Printable makes a path safe to print on a terminal: control characters
// (which could move the cursor or rewrite a prompt, e.g. a file name
// containing "\x1b[2K") are shown as \xNN escapes. Everything else,
// including non-ASCII letters, is kept.
func Printable(s string) string {
	if !strings.ContainsFunc(s, isControl) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if isControl(r) {
			fmt.Fprintf(&b, "\\x%02x", r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// isControl matches C0 controls, DEL and the C1 controls some terminals
// also act on.
func isControl(r rune) bool {
	return r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f)
}

// tilde shortens a path under home for display, and makes it printable.
func tilde(home, p string) string {
	if home != "" && home != "/" && strings.HasPrefix(p, home+"/") {
		p = "~" + strings.TrimPrefix(p, home)
	}
	return Printable(p)
}
