// Package fsize measures how much disk space a directory tree uses, the way
// `du -x` does: allocated blocks (not apparent file size), hard-linked files
// counted once, never following symlinks and never crossing into another
// filesystem. `tw disk` and `tw clean` both use it.
//
// It reads the real filesystem with os.Lstat instead of going through
// platform.FS: it needs the raw syscall.Stat_t (blocks, device, inode) that
// only the OS provides. Tests use real temp directories.
package fsize

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"
)

// Result is the usage of one tree.
type Result struct {
	Bytes  int64     `json:"bytes"`        // allocated size (blocks × 512)
	Files  int64     `json:"files"`        // regular files, symlinks etc. (not dirs)
	Dirs   int64     `json:"dirs"`         // directories, including the root
	Newest time.Time `json:"newest_mtime"` // most recent modification in the tree
	Errors int64     `json:"errors"`       // entries skipped because they could not be read
}

// add merges another result into r.
func (r *Result) add(o Result) {
	r.Bytes += o.Bytes
	r.Files += o.Files
	r.Dirs += o.Dirs
	r.Errors += o.Errors
	if o.Newest.After(r.Newest) {
		r.Newest = o.Newest
	}
}

// touch records a modification time.
func (r *Result) touch(t time.Time) {
	if t.After(r.Newest) {
		r.Newest = t
	}
}

// MatchFunc decides whether a directory should be reported on its own (see
// Scanner.Find). path is the full path, name its last element.
type MatchFunc func(path, name string) bool

// Options configure a Scanner.
type Options struct {
	// Workers caps how many directories are read at the same time.
	// 0 means 4 × the number of CPUs (reading directories mostly waits on
	// the disk, so more workers than CPUs helps).
	Workers int
	// Progress, if set, is called with each directory as it is entered.
	// It is called from several goroutines at once, so it must be safe for
	// concurrent use (e.g. store into an atomic.Value).
	Progress func(dir string)
}

// fileKey identifies a file on the machine: the same (device, inode) pair
// means the same data, even under different names (a hard link).
type fileKey struct{ dev, ino uint64 }

// Scanner sizes trees. One Scanner remembers every hard-linked file it has
// seen, so measuring several trees with it never counts shared data twice.
// It is safe for concurrent use.
type Scanner struct {
	opts Options
	// slots is a semaphore: a buffered channel with one token per worker.
	// Sending takes a slot, receiving frees it.
	slots chan struct{}

	mu   sync.Mutex
	seen map[fileKey]bool
}

// NewScanner returns a Scanner.
func NewScanner(opts Options) *Scanner {
	if opts.Workers <= 0 {
		opts.Workers = 4 * runtime.NumCPU()
	}
	return &Scanner{
		opts:  opts,
		slots: make(chan struct{}, opts.Workers),
		seen:  map[fileKey]bool{},
	}
}

// Size measures one tree with a fresh Scanner. Use a shared Scanner (Size or
// Find methods) when measuring several trees that may share hard links.
func Size(ctx context.Context, root string, opts Options) (Result, error) {
	return NewScanner(opts).Size(ctx, root)
}

// Size measures the tree at root.
func (s *Scanner) Size(ctx context.Context, root string) (Result, error) {
	return s.Find(ctx, root, nil, nil)
}

// Find measures the tree at root like Size and, on the way, reports every
// directory below root for which match returns true. A matched directory is
// sized as a unit, passed to found, and still counted in the total; Find does
// not look for further matches inside it (a node_modules inside a
// node_modules is part of the outer one). root itself is never matched.
//
// found is called from several goroutines, so it must be safe for concurrent
// use. Unreadable entries are counted in Result.Errors, not returned as
// errors; the error is only for a bad root or a cancelled ctx.
func (s *Scanner) Find(ctx context.Context, root string, match MatchFunc, found func(path string, r Result)) (Result, error) {
	info, err := os.Lstat(root)
	if err != nil {
		return Result{}, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return Result{}, &fs.PathError{Op: "stat", Path: root, Err: syscall.ENOTSUP}
	}

	var r Result
	s.count(&r, info, st)
	if info.IsDir() {
		w := walker{s: s, dev: st.Dev, match: match, found: found}
		r.add(w.dir(ctx, root, match != nil))
	}
	if err := ctx.Err(); err != nil {
		return r, err
	}
	return r, nil
}

// count adds one entry's own size to r. Directories are counted as dirs;
// everything else as a file, with hard links counted only the first time.
func (s *Scanner) count(r *Result, info fs.FileInfo, st *syscall.Stat_t) {
	r.touch(info.ModTime())
	if info.IsDir() {
		r.Dirs++
		r.Bytes += allocated(st)
		return
	}
	r.Files++
	if st.Nlink > 1 && !s.firstSighting(fileKey{st.Dev, st.Ino}) {
		return
	}
	r.Bytes += allocated(st)
}

// firstSighting records a hard-linked file and reports whether it is new.
func (s *Scanner) firstSighting(k fileKey) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen[k] {
		return false
	}
	s.seen[k] = true
	return true
}

// walker carries the settings of one Find call through the recursion.
type walker struct {
	s     *Scanner
	dev   uint64 // device of the root: entries elsewhere are other mounts
	match MatchFunc
	found func(string, Result)
}

// dir returns the usage of everything inside path (not path itself, which
// the caller already counted). Subdirectories are measured in parallel while
// a worker slot is free, and inline otherwise.
func (w walker) dir(ctx context.Context, path string, matching bool) Result {
	var r Result
	if ctx.Err() != nil {
		return r
	}
	if w.s.opts.Progress != nil {
		w.s.opts.Progress(path)
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		r.Errors++ // typically permission denied: skip, don't fail
		return r
	}

	var (
		mu sync.Mutex // guards r while child goroutines add to it
		wg sync.WaitGroup
	)
	for _, e := range entries {
		child := filepath.Join(path, e.Name())
		info, err := os.Lstat(child) // Lstat: a symlink is measured, never followed
		if err != nil {
			mu.Lock()
			r.Errors++
			mu.Unlock()
			continue
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || st.Dev != w.dev {
			continue // another filesystem mounted here: like du -x, skip it
		}

		var own Result
		w.s.count(&own, info, st)
		if !info.IsDir() {
			mu.Lock()
			r.add(own)
			mu.Unlock()
			continue
		}

		isMatch := matching && w.match(child, e.Name())
		measure := func() {
			sub := w.dir(ctx, child, matching && !isMatch)
			sub.add(own)
			if isMatch {
				w.found(child, sub)
			}
			mu.Lock()
			r.add(sub)
			mu.Unlock()
		}

		// Try to take a worker slot without waiting. If all are busy, do
		// the work in this goroutine instead: waiting here could deadlock,
		// because the slot holders may themselves be waiting on us.
		select {
		case w.s.slots <- struct{}{}:
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { <-w.s.slots }()
				measure()
			}()
		default:
			measure()
		}
	}
	wg.Wait()
	return r
}

// allocated is the space a file really occupies: st_blocks is always in
// 512-byte units, whatever the filesystem's block size. Sparse files use
// less than their length, small files more.
func allocated(st *syscall.Stat_t) int64 {
	return st.Blocks * 512
}

// Allocated returns the allocated size of a file from its FileInfo, falling
// back to the apparent size when the FileInfo does not come from the OS
// (e.g. a test fake).
func Allocated(info fs.FileInfo) int64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return allocated(st)
	}
	return info.Size()
}
