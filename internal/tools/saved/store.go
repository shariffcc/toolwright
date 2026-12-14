package saved

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/pelletier/go-toml/v2"
)

// FileName is the store's file name inside the toolwright config dir.
const FileName = "commands.toml"

// Entry is one saved command.
type Entry struct {
	Name        string    `json:"name" toml:"-"`
	Command     string    `json:"command" toml:"command"`
	Description string    `json:"description,omitempty" toml:"description,omitempty"`
	Created     time.Time `json:"created,omitzero" toml:"created,omitempty"`
	Updated     time.Time `json:"updated,omitzero" toml:"updated,omitempty"`
}

// file is the TOML layout: one [commands.<name>] table per command.
type file struct {
	Commands map[string]Entry `toml:"commands"`
}

// Owner is who should own the file when tw runs under sudo (the user who
// ran sudo), so their own 0600 file does not end up owned by root.
type Owner struct {
	UID, GID int
}

// Store reads and writes commands.toml.
type Store struct {
	Path  string
	Owner *Owner // nil: leave ownership alone
}

// Load returns every saved command, sorted by name. A missing file means
// nothing is saved yet.
func (s Store) Load() ([]Entry, error) {
	data, err := os.ReadFile(s.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var f file
	if err := toml.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("reading %s: %w", s.Path, err)
	}
	entries := make([]Entry, 0, len(f.Commands))
	for name, e := range f.Commands {
		e.Name = name
		entries = append(entries, e)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	return entries, nil
}

// Find returns the entry called name.
func Find(entries []Entry, name string) (Entry, bool) {
	for _, e := range entries {
		if e.Name == name {
			return e, true
		}
	}
	return Entry{}, false
}

// Save writes entries to the store, replacing the whole file atomically.
func (s Store) Save(entries []Entry) error {
	f := file{Commands: make(map[string]Entry, len(entries))}
	for _, e := range entries {
		f.Commands[e.Name] = e
	}
	var buf bytes.Buffer
	buf.WriteString("# Saved commands for `tw run`. Managed by `tw save` and `tw saved rm`.\n")
	enc := toml.NewEncoder(&buf)
	if err := enc.Encode(f); err != nil {
		return err
	}
	return writeAtomic(s.Path, buf.Bytes(), s.Owner)
}

// writeAtomic replaces path with data so that a reader (or a crash) only
// ever sees the old file or the new one, never half of it:
//
//  1. write a temp file in the same directory (os.CreateTemp opens it with
//     O_EXCL and mode 0600, so it never reuses or follows anything already
//     there);
//  2. fsync it, so its bytes are on disk before it gets the real name;
//  3. rename it over the old file: on the same filesystem a rename is
//     atomic.
//
// The old file is never opened for writing, so it is never truncated.
func writeAtomic(path string, data []byte, owner *Owner) (err error) {
	dir := filepath.Dir(path)
	if err := mkdirAllOwned(dir, owner); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	// A named result (err) lets this deferred cleanup see whether the
	// function is returning an error, and remove the temp file if so.
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()

	if err = tmp.Chmod(0o600); err != nil {
		return err
	}
	if owner != nil {
		if err = tmp.Chown(owner.UID, owner.GID); err != nil {
			return err
		}
	}
	if _, err = tmp.Write(data); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	if err = os.Rename(tmpName, path); err != nil {
		return err
	}
	// Sync the directory too, so the rename itself survives a crash.
	// Not every filesystem supports it; the file is already in place.
	if d, derr := os.Open(dir); derr == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// mkdirAllOwned is os.MkdirAll that also gives every directory it creates
// to owner. Under sudo, MkdirAll alone would leave a new ~/.config or
// ~/.config/toolwright owned by root with mode 0700, and the user could
// no longer reach their own files without sudo.
func mkdirAllOwned(dir string, owner *Owner) error {
	// Collect the missing directories, deepest first.
	var missing []string
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Lstat(d); err == nil || filepath.Dir(d) == d {
			break
		}
		missing = append(missing, d)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if owner == nil {
		return nil
	}
	for _, d := range missing {
		if err := os.Lchown(d, owner.UID, owner.GID); err != nil {
			return err
		}
	}
	return nil
}
