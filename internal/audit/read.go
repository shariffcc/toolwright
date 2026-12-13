package audit

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"syscall"
	"time"

	"github.com/shariffcc/toolwright/internal/apperr"
)

// DefaultLimit is how many entries the viewer shows by default.
const DefaultLimit = 50

// Query selects entries. Zero values match everything.
type Query struct {
	Since  time.Time // entries at or after this time
	Tool   string    // e.g. "clean" or "ports"
	Caller string    // "cli" or "mcp"
	Limit  int       // the most recent N matches; 0 means all
}

// Log is what Read found.
type Log struct {
	Path    string  `json:"path"`    // the live log; the rotated one is Path + ".1"
	Entries []Entry `json:"entries"` // oldest first
	Matched int     `json:"matched"` // entries that matched, before Limit
	Damaged int     `json:"damaged"` // lines that are not a valid entry
}

// Read returns the entries of the log at path that match q: first those
// in the rotated <path>.1, then those in <path>, oldest first. A missing
// file has no entries. Damaged or partial lines are skipped and counted.
//
// Read holds a shared lock on <path>.lock, the lock Write holds exclusively
// while it rotates and appends, so a rotation can never happen between
// reading the two files (which would show entries twice or skip them).
func Read(path string, q Query) (Log, error) {
	unlock, err := readLock(path + ".lock")
	if err != nil {
		return Log{}, err
	}
	defer unlock()

	log := Log{Path: path, Entries: []Entry{}}
	for _, name := range []string{path + ".1", path} {
		if err := readFile(name, q, &log); err != nil {
			return Log{}, err
		}
	}
	if q.Limit > 0 && len(log.Entries) > q.Limit {
		log.Entries = log.Entries[len(log.Entries)-q.Limit:]
	}
	return log, nil
}

// readLock takes the shared lock. The lock file is never created here: a
// reader running under sudo would otherwise leave a root-owned file the
// user's own tw could not open. No lock file means no writer ever ran.
func readLock(name string) (func(), error) {
	f, err := os.Open(name) //nolint:gosec // our own state file
	if errors.Is(err, fs.ErrNotExist) {
		return func() {}, nil
	}
	if err != nil {
		return nil, openErr(name, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH); err != nil { //nolint:gosec // Fd fits in int on Linux
		_ = f.Close()
		return nil, fmt.Errorf("locking audit log: %w", err)
	}
	return func() { _ = f.Close() }, nil
}

// readFile adds the matching entries of one file to log.
func readFile(name string, q Query, log *Log) error {
	f, err := os.Open(name) //nolint:gosec // our own state file
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return openErr(name, err)
	}
	defer func() { _ = f.Close() }()

	// bufio.Reader instead of Scanner: Scanner stops at a fixed maximum
	// line length, and an entry with long args must not end the read.
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var e Entry
			if json.Unmarshal(line, &e) != nil || e.Time.IsZero() {
				log.Damaged++
			} else if q.matches(e) {
				log.Matched++
				log.Entries = append(log.Entries, e)
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading audit log: %w", err)
		}
	}
}

// openErr explains a file tw cannot open. A log written while tw ran
// under sudo can be root's (0600): that is permission_denied, with the fix.
func openErr(name string, err error) error {
	if errors.Is(err, fs.ErrPermission) {
		return apperr.Wrap(apperr.CodePermissionDenied, err,
			"cannot read %s: it belongs to another user (written by tw under sudo?); run with sudo", name)
	}
	return fmt.Errorf("reading audit log: %w", err)
}

func (q Query) matches(e Entry) bool {
	return (q.Since.IsZero() || !e.Time.Before(q.Since)) &&
		(q.Tool == "" || e.Tool == q.Tool) &&
		(q.Caller == "" || e.Caller == q.Caller)
}
