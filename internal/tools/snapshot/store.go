package snapshot

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/shariffcc/toolwright/internal/platform"
)

// stampLayout is the fixed-width UTC time at the start of every file name,
// so names sort by time and the optional name parses back unambiguously.
const stampLayout = "20060102T150405Z"

// Dir returns the snapshot folder under the state dir
// (~/.local/state/toolwright/snapshots).
func Dir(stateDir string) string {
	return filepath.Join(stateDir, "toolwright", "snapshots")
}

// validName: letters, digits, '.', '_' and '-', starting with a letter or
// digit, at most 64 characters. No '/' can reach a path.
var validName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// reservedNames are the subcommands: `tw snapshot list` must list, never
// save a snapshot called "list".
var reservedNames = []string{"list", "diff", "rm", "help"}

// ValidName checks a snapshot name given to `tw snapshot [name]`.
func ValidName(name string) error {
	if !validName.MatchString(name) {
		return fmt.Errorf("invalid snapshot name %q: use letters, digits, '.', '_' and '-' (at most 64, starting with a letter or digit)", name)
	}
	if slices.Contains(reservedNames, name) {
		return fmt.Errorf("%q is a subcommand of tw snapshot, not a valid name", name)
	}
	return nil
}

// FileName is the file a snapshot taken at t is saved as.
func FileName(t time.Time, name string) string {
	s := t.UTC().Format(stampLayout)
	if name != "" {
		s += "-" + name
	}
	return s + ".json"
}

// Entry is one saved snapshot, as listed.
type Entry struct {
	File    string    `json:"file"`
	Name    string    `json:"name,omitempty"`
	TakenAt time.Time `json:"taken_at"`
	AsRoot  bool      `json:"as_root"`
	Size    int64     `json:"size"`
}

// ParseFileName splits a snapshot file name into its time and name. ok is
// false for files tw did not write.
func ParseFileName(file string) (t time.Time, name string, ok bool) {
	base, found := strings.CutSuffix(file, ".json")
	if !found || len(base) < len(stampLayout) {
		return time.Time{}, "", false
	}
	t, err := time.Parse(stampLayout, base[:len(stampLayout)])
	if err != nil {
		return time.Time{}, "", false
	}
	rest := base[len(stampLayout):]
	switch {
	case rest == "":
		return t, "", true
	case strings.HasPrefix(rest, "-") && validName.MatchString(rest[1:]):
		return t, rest[1:], true
	}
	return time.Time{}, "", false
}

// List returns the snapshots in dir, oldest first. A missing folder is no
// snapshots. A file that cannot be read or parsed is listed from its name
// with a warning.
func List(fsys platform.FS, dir string) ([]Entry, []string, error) {
	des, err := fsys.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return []Entry{}, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("reading %s: %w", dir, err)
	}
	entries := []Entry{}
	var warnings []string
	for _, de := range des {
		t, name, ok := ParseFileName(de.Name())
		if !ok || !de.Type().IsRegular() {
			continue
		}
		e := Entry{File: de.Name(), Name: name, TakenAt: t}
		if info, err := de.Info(); err == nil {
			e.Size = info.Size()
		}
		snap, err := Load(fsys, filepath.Join(dir, de.Name()))
		if err != nil {
			warnings = append(warnings, err.Error())
		} else {
			e.TakenAt, e.AsRoot = snap.TakenAt, snap.AsRoot
		}
		entries = append(entries, e)
	}
	// File names start with the UTC time, so name order is time order.
	slices.SortFunc(entries, func(a, b Entry) int { return strings.Compare(a.File, b.File) })
	return entries, warnings, nil
}

// Load reads one snapshot file.
func Load(fsys platform.FS, path string) (Snapshot, error) {
	data, err := fsys.ReadFile(path)
	if err != nil {
		return Snapshot{}, fmt.Errorf("reading snapshot %s: %w", filepath.Base(path), err)
	}
	var s Snapshot
	if err := json.Unmarshal(data, &s); err != nil {
		return Snapshot{}, fmt.Errorf("snapshot %s is damaged: %w", filepath.Base(path), err)
	}
	if s.Format > FormatVersion {
		return Snapshot{}, fmt.Errorf("snapshot %s was written by a newer tw (format %d)", filepath.Base(path), s.Format)
	}
	s.Normalize()
	return s, nil
}

// ErrNoMatch means no snapshot matched a reference.
var ErrNoMatch = errors.New("no such snapshot")

// AmbiguousError means a reference matched several snapshots.
type AmbiguousError struct {
	Ref     string
	Matches []string
}

func (e *AmbiguousError) Error() string {
	return fmt.Sprintf("%q matches %d snapshots (%s): give the full file name", e.Ref, len(e.Matches), strings.Join(e.Matches, ", "))
}

// Resolve finds the snapshot a user means by ref, among entries (oldest
// first). The user's text is only compared with listed file names, never
// joined into a path. In order:
//
//  1. the full file name, with or without ".json";
//  2. the snapshot name: the latest one with that name, or with strict
//     (for rm) an error if several share it;
//  3. a unique prefix of the file name, e.g. "20261214" or "20261214T09".
func Resolve(entries []Entry, ref string, strict bool) (Entry, error) {
	for _, e := range entries {
		if e.File == ref || e.File == ref+".json" {
			return e, nil
		}
	}
	var named []Entry
	for _, e := range entries {
		if e.Name != "" && e.Name == ref {
			named = append(named, e)
		}
	}
	switch {
	case len(named) == 1, len(named) > 1 && !strict:
		return named[len(named)-1], nil
	case len(named) > 1:
		return Entry{}, &AmbiguousError{Ref: ref, Matches: files(named)}
	}
	var prefixed []Entry
	if ref != "" {
		for _, e := range entries {
			if strings.HasPrefix(e.File, ref) {
				prefixed = append(prefixed, e)
			}
		}
	}
	switch len(prefixed) {
	case 0:
		return Entry{}, fmt.Errorf("%w: %q (see tw snapshot list)", ErrNoMatch, ref)
	case 1:
		return prefixed[0], nil
	}
	return Entry{}, &AmbiguousError{Ref: ref, Matches: files(prefixed)}
}

func files(entries []Entry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.File)
	}
	return out
}

// Encode renders a snapshot as the file content: indented JSON, so a
// snapshot can be read or diffed by hand.
func Encode(s Snapshot) ([]byte, error) {
	s.Format = FormatVersion
	s.Normalize()
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}
