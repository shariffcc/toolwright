// Package audit appends one JSON line per destructive action and per MCP tool
// call to ~/.local/state/toolwright/audit.jsonl. Entries are never rewritten:
// at MaxSize the file is renamed to audit.jsonl.1 (replacing an older one)
// and a new file is started.
package audit

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/shariffcc/toolwright/internal/redact"
)

// MaxSize is the size at which the log is rotated.
const MaxSize = 10 << 20 // 10 MiB

// Entry is one audit record.
type Entry struct {
	Time   time.Time `json:"time"`
	Caller string    `json:"caller"` // "cli" now; "mcp" from v1.1
	Tool   string    `json:"tool"`
	Action string    `json:"action"` // stable action ID from the plan
	Kind   string    `json:"kind"`
	Target string    `json:"target"`
	Result string    `json:"result"` // done | failed | skipped (cli); ok | error (mcp)
	Error  string    `json:"error,omitempty"`
	User   string    `json:"user,omitempty"`
	Sudo   bool      `json:"sudo,omitempty"`
	// Since v1.1. Args are the call's arguments; Write redacts them.
	Args      map[string]any `json:"args,omitempty"`
	ErrorCode string         `json:"error_code,omitempty"`
}

// Owner is the uid/gid that should own newly created audit files. Under sudo,
// files in the user's home would otherwise be owned by root and the user
// could no longer append to their own log.
type Owner struct {
	UID, GID int
}

// Writer appends entries to a JSONL file.
type Writer struct {
	path  string
	owner *Owner     // nil: leave ownership alone
	mu    sync.Mutex // one entry at a time, so lines never interleave
	now   func() time.Time
	max   int64 // rotation size; MaxSize except in tests
}

// NewWriter creates a Writer for path. owner may be nil.
func NewWriter(path string, owner *Owner) *Writer {
	return &Writer{path: path, owner: owner, now: time.Now, max: MaxSize}
}

// Path returns the log file location.
func (w *Writer) Path() string { return w.path }

// Write appends e as one JSON line. Time is filled in if zero, and string
// values in Args are redacted (secret patterns, URL credentials and query
// strings) so the log never stores a token an agent passed along.
func (w *Writer) Write(e Entry) error {
	w.mu.Lock()
	defer w.mu.Unlock()

	if e.Time.IsZero() {
		e.Time = w.now().UTC()
	}
	if e.Args != nil {
		e.Args, _ = redact.Value(e.Args).(map[string]any)
	}
	// Errors and targets can echo input (a bad URL with a password in it).
	e.Target, e.Error = redact.String(e.Target), redact.String(e.Error)
	line, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("encoding audit entry: %w", err)
	}

	dir := filepath.Dir(w.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating audit dir: %w", err)
	}

	// Several tw processes may write at once (a long-running `tw mcp` and a
	// `tw clean`). The mutex above only covers this process, so the check,
	// the rotation and the append happen under an flock on a lock file:
	// without it, two processes could both see a full log and both rename
	// it, and the second rename would replace the first, full backup.
	unlock, err := w.lock()
	if err != nil {
		return err
	}
	defer unlock()

	if err := w.rotateIfFull(); err != nil {
		return err
	}
	_, statErr := os.Stat(w.path)
	created := errors.Is(statErr, fs.ErrNotExist)

	// O_APPEND makes every write land at the end of the file.
	f, err := os.OpenFile(w.path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("opening audit log: %w", err)
	}
	// A deferred Close would hide write errors; close explicitly and report.
	if _, err := f.Write(append(line, '\n')); err != nil {
		_ = f.Close()
		return fmt.Errorf("writing audit log: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("closing audit log: %w", err)
	}
	if created {
		w.chown(dir)
		w.chown(w.path)
	}
	return nil
}

// lock takes an exclusive flock on <path>.lock and returns the unlock func.
// flock(2) locks belong to the open file, so even two Writers in one process
// exclude each other; the lock is released when the file is closed.
func (w *Writer) lock() (func(), error) {
	name := w.path + ".lock"
	_, statErr := os.Stat(name)
	f, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("opening audit lock: %w", err)
	}
	if errors.Is(statErr, fs.ErrNotExist) {
		w.chown(name)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil { //nolint:gosec // Fd fits in int on Linux
		_ = f.Close()
		return nil, fmt.Errorf("locking audit log: %w", err)
	}
	return func() { _ = f.Close() }, nil
}

// rotateIfFull renames a full log to <path>.1. Rename keeps the file's
// mode (0600) and never rewrites an entry. Called with the lock held.
func (w *Writer) rotateIfFull() error {
	info, err := os.Stat(w.path)
	if err != nil || info.Size() < w.max {
		return nil //nolint:nilerr // a missing log simply needs no rotation
	}
	if err := os.Rename(w.path, w.path+".1"); err != nil {
		return fmt.Errorf("rotating audit log: %w", err)
	}
	return nil
}

// chown gives a file created under sudo to the invoking user (best effort).
func (w *Writer) chown(name string) {
	if w.owner != nil {
		_ = os.Lchown(name, w.owner.UID, w.owner.GID)
	}
}
