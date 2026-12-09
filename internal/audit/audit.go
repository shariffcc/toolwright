// Package audit appends one JSON line per destructive action to
// ~/.local/state/toolwright/audit.jsonl. The file is append-only: entries are
// never rewritten. The `tw audit` viewer arrives in v0.2.
package audit

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Entry is one audit record.
type Entry struct {
	Time   time.Time `json:"time"`
	Caller string    `json:"caller"` // "cli" now; "mcp" from v0.2
	Tool   string    `json:"tool"`
	Action string    `json:"action"` // stable action ID from the plan
	Kind   string    `json:"kind"`
	Target string    `json:"target"`
	Result string    `json:"result"` // done | failed
	Error  string    `json:"error,omitempty"`
	User   string    `json:"user,omitempty"`
	Sudo   bool      `json:"sudo,omitempty"`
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
}

// NewWriter creates a Writer for path. owner may be nil.
func NewWriter(path string, owner *Owner) *Writer {
	return &Writer{path: path, owner: owner, now: time.Now}
}

// Path returns the log file location.
func (w *Writer) Path() string { return w.path }

// Write appends e as one JSON line. Time is filled in if zero.
func (w *Writer) Write(e Entry) error {
	w.mu.Lock()
	defer w.mu.Unlock()

	if e.Time.IsZero() {
		e.Time = w.now().UTC()
	}
	line, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("encoding audit entry: %w", err)
	}

	dir := filepath.Dir(w.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating audit dir: %w", err)
	}
	_, statErr := os.Stat(w.path)
	created := os.IsNotExist(statErr)

	// O_APPEND makes every write land at the end of the file, even if another
	// tw process is writing at the same time.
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
	if created && w.owner != nil {
		_ = os.Lchown(dir, w.owner.UID, w.owner.GID) // best effort
		_ = os.Lchown(w.path, w.owner.UID, w.owner.GID)
	}
	return nil
}
