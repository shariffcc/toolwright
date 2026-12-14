package clean

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/fsize"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/units"
)

// The user's Trash follows the freedesktop.org Trash specification:
//
//	~/.local/share/Trash/files/<name>             the trashed file or folder
//	~/.local/share/Trash/info/<name>.trashinfo    where it came from and when
//
// Only the home Trash is cleaned. Trash folders on other drives
// ($mount/.Trash-<uid>) are left alone.
const (
	trashIDPrefix   = "clean.trash."
	trashRel        = ".local/share/Trash"
	trashInfoSuffix = ".trashinfo"
	// trashDateLayout is DeletionDate's format: local time, no time zone.
	trashDateLayout = "2006-01-02T15:04:05"
)

// trashInfo is the content of one .trashinfo file.
type trashInfo struct {
	Path    string    // original location (decoded); "" if missing
	RawDate string    // DeletionDate exactly as written
	Deleted time.Time // DeletionDate, in local time
}

// parseTrashInfo reads a .trashinfo file:
//
//	[Trash Info]
//	Path=/home/me/notes%20old.txt
//	DeletionDate=2024-01-02T03:04:05
//
// Keys outside the [Trash Info] group are ignored. A missing or malformed
// DeletionDate is an error: the item is then left alone.
func parseTrashInfo(data []byte) (trashInfo, error) {
	var (
		info    trashInfo
		inGroup bool
	)
	// strings.Split, not bufio.Scanner: a Scanner stops at lines over
	// 64 KiB, and an over-long Path= line would hide the DeletionDate.
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			inGroup = line == "[Trash Info]"
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || !inGroup {
			continue
		}
		switch strings.TrimSpace(key) {
		case "Path":
			value = strings.TrimSpace(value)
			// The path is URL-encoded ("%20" for a space).
			if decoded, err := url.PathUnescape(value); err == nil {
				value = decoded
			}
			info.Path = value
		case "DeletionDate":
			info.RawDate = strings.TrimSpace(value)
		}
	}
	if info.RawDate == "" {
		return info, errors.New("no DeletionDate")
	}
	t, err := time.ParseInLocation(trashDateLayout, info.RawDate, time.Local)
	if err != nil {
		return info, fmt.Errorf("bad DeletionDate %q", info.RawDate)
	}
	info.Deleted = t
	return info, nil
}

// trashItem is one trashed file or folder with a readable .trashinfo.
type trashItem struct {
	name string // entry name in files/
	file string // full path of files/<name>
	info string // full path of info/<name>.trashinfo
	trashInfo
}

// trashDirs returns the Trash folder and its files/ and info/ subfolders.
func trashDirs(home string) (root, files, info string) {
	root = filepath.Join(home, trashRel)
	return root, filepath.Join(root, "files"), filepath.Join(root, "info")
}

// checkTrashDirs makes sure the Trash path has no symlink in it below the
// home directory, and that Trash, files/ and info/ are real directories.
// A link there could point a delete somewhere else entirely, so nothing
// is touched. exists is false when there is no Trash at all.
func checkTrashDirs(fsys platform.FS, home string) (exists bool, err error) {
	root, files, info := trashDirs(home)
	if _, err := fsys.Lstat(root); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	for _, dir := range []string{filepath.Join(home, ".local"), filepath.Join(home, ".local/share"), root, files, info} {
		st, err := fsys.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) && (dir == files || dir == info) {
			continue // an empty Trash may lack one of them
		}
		if err != nil {
			return true, err
		}
		if !st.IsDir() { // Lstat: a symlink is not a directory
			return true, fmt.Errorf("%s is not a plain directory", dir)
		}
	}
	return true, nil
}

// scanTrash lists the trashed items that have a readable .trashinfo, in
// name order. Orphans (an item without .trashinfo, or a .trashinfo whose
// item is gone) and unreadable .trashinfo files become warnings: they are
// reported, never deleted, because tw cannot tell when they were trashed.
func scanTrash(fsys platform.FS, home string) ([]trashItem, []string, error) {
	exists, err := checkTrashDirs(fsys, home)
	if err != nil || !exists {
		return nil, nil, err
	}
	_, filesDir, infoDir := trashDirs(home)
	infoEntries, err := fsys.ReadDir(infoDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, nil, err
	}
	fileEntries, err := fsys.ReadDir(filesDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, nil, err
	}

	var (
		items    []trashItem
		warnings []string
		orphans  []string
		hasInfo  = map[string]bool{}
	)
	for _, e := range infoEntries {
		base, ok := strings.CutSuffix(e.Name(), trashInfoSuffix)
		if !ok || base == "" {
			continue // not a .trashinfo: ignore it
		}
		hasInfo[base] = true
		infoPath := filepath.Join(infoDir, e.Name())
		if !e.Type().IsRegular() {
			warnings = append(warnings, fmt.Sprintf("trash: %s is not a regular file, leaving %s alone", printable(infoPath), printable(base)))
			continue
		}
		data, err := fsys.ReadFile(infoPath)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("trash: cannot read %s: %v", printable(infoPath), err))
			continue
		}
		ti, err := parseTrashInfo(data)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("trash: %s: %s, leaving %s alone", printable(infoPath), printable(err.Error()), printable(base)))
			continue
		}
		filePath := filepath.Join(filesDir, base)
		if _, err := fsys.Lstat(filePath); err != nil {
			orphans = append(orphans, infoPath)
			continue
		}
		items = append(items, trashItem{name: base, file: filePath, info: infoPath, trashInfo: ti})
	}
	for _, e := range fileEntries {
		if !hasInfo[e.Name()] {
			orphans = append(orphans, filepath.Join(filesDir, e.Name()))
		}
	}
	if len(orphans) > 0 {
		sort.Strings(orphans)
		shown := orphans
		if len(shown) > 3 {
			shown = shown[:3]
		}
		more := ""
		if len(orphans) > len(shown) {
			more = fmt.Sprintf(" and %d more", len(orphans)-len(shown))
		}
		warnings = append(warnings, fmt.Sprintf(
			"trash: %d entries without a matching item or .trashinfo were left alone: %s%s",
			len(orphans), printable(strings.Join(shown, ", ")), more))
	}
	sort.Slice(items, func(i, j int) bool { return items[i].name < items[j].name })
	return items, warnings, nil
}

// trashID is the action ID for a trashed item. confirm.ID drops characters
// outside a-z, 0-9, '.', '_' and '-', so a name written entirely in, say,
// Cyrillic would leave nothing; a short hash of the name stands in then.
func trashID(name string) string {
	id := confirm.ID("clean", "trash", name)
	if !strings.HasPrefix(id, trashIDPrefix) {
		sum := sha256.Sum256([]byte(name))
		id = trashIDPrefix + hex.EncodeToString(sum[:4])
	}
	return id
}

// trashDescription depends only on the .trashinfo, not on the clock, so
// the executor can rebuild it and know the item is the one previewed.
func (d Deps) trashDescription(it trashItem) string {
	what := it.Path
	if what == "" {
		what = it.file
	}
	return fmt.Sprintf("Delete %s from the Trash (deleted %s)",
		printable(d.tilde(what)), it.Deleted.Format("2006-01-02 15:04:05"))
}

// printable makes a name safe to show on a terminal and in the confirm
// prompt: control characters (a Path= or file name containing "\x1b[2K"
// could otherwise move the cursor or rewrite the prompt) become \xNN.
func printable(s string) string {
	isControl := func(r rune) bool { return r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) }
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

// trashCandidate is an item old enough to delete, with its action.
type trashCandidate struct {
	item   trashItem
	action confirm.Action
}

// trashCandidates lists one delete action per item deleted longer ago than
// olderThan. size measures an item (nil: Bytes stays 0). IDs that collide
// after confirm.ID's clean-up get a hash suffix, like uniqueID does.
func (d Deps) trashCandidates(items []trashItem, olderThan time.Duration, size func(string) int64) []trashCandidate {
	now := d.now()
	taken := map[string]bool{}
	var out []trashCandidate
	for _, it := range items {
		if now.Sub(it.Deleted) < olderThan {
			continue
		}
		id := trashID(it.name)
		if taken[id] {
			sum := sha256.Sum256([]byte(it.name))
			id += "-" + hex.EncodeToString(sum[:4])
		}
		taken[id] = true
		var n int64
		if size != nil {
			n = size(it.file)
		}
		out = append(out, trashCandidate{item: it, action: confirm.Action{
			ID:          id,
			Kind:        confirm.KindDelete,
			Target:      it.file,
			Description: d.trashDescription(it),
			Bytes:       n,
		}})
	}
	return out
}

// trash plans one deletion per Trash item older than TrashOlderThan.
func (b *builder) trash(ctx context.Context) planned {
	home := b.d.Identity.Home
	if home == "" {
		return skipped(CatTrash, "home directory unknown")
	}
	items, warnings, err := scanTrash(b.d.FS, home)
	if err != nil {
		return skipped(CatTrash, err.Error())
	}
	size := func(p string) int64 {
		r, err := b.scanner.Size(ctx, p)
		if err != nil {
			return 0
		}
		return r.Bytes
	}
	var actions []confirm.Action
	for _, c := range b.d.trashCandidates(items, b.o.TrashOlderThan, size) {
		c.action.ID = b.uniqueID(c.action.ID, c.item.name)
		actions = append(actions, c.action)
	}
	p := newPlanned(CatTrash, actions)
	p.warnings = warnings
	return p
}

// trashDeleter re-checks and deletes Trash items for the Executor. The
// Trash is read again once, on first use, and every action must match an
// item from that fresh read exactly (ID, target and description, which
// carries the DeletionDate).
type trashDeleter struct {
	d     Deps
	o     Options
	cats  []string
	fresh map[string]trashCandidate // by action ID
	err   error
}

func newTrashDeleter(d Deps, o Options, cats []string) *trashDeleter {
	t := &trashDeleter{d: d, o: o, cats: cats, fresh: map[string]trashCandidate{}}
	if d.Identity.Home == "" {
		t.err = errors.New("home directory unknown")
		return t
	}
	items, _, err := scanTrash(d.FS, d.Identity.Home)
	if err != nil {
		t.err = err
		return t
	}
	for _, c := range d.trashCandidates(items, o.TrashOlderThan, nil) {
		t.fresh[c.action.ID] = c
	}
	return t
}

// delete removes one approved item and its .trashinfo.
func (t *trashDeleter) delete(a confirm.Action) error {
	// The guarantee that a plain `tw clean --yes` never empties the Trash
	// must hold even for a plan built elsewhere.
	if !slices.Contains(t.cats, CatTrash) {
		return fmt.Errorf("%s: trash was not selected (use --only trash)", a.ID)
	}
	if t.err != nil {
		return fmt.Errorf("%s: %w", a.ID, t.err)
	}
	c, ok := t.fresh[a.ID]
	if a.Kind != confirm.KindDelete || !ok || c.action.Target != a.Target || c.action.Description != a.Description {
		return changed(a.ID)
	}
	it := c.item
	home := t.d.Identity.Home
	_, filesDir, infoDir := trashDirs(home)
	if filepath.Dir(it.file) != filesDir || filepath.Dir(it.info) != infoDir || strings.Contains(it.name, "/") ||
		it.name == "." || it.name == ".." {
		return fmt.Errorf("%s: refusing to delete %q: not an item in the Trash", a.ID, a.Target)
	}

	// Open files/ and info/ first, then check the path: every operation
	// below goes through these handles (os.Root), so a folder swapped for
	// a symlink after the checks cannot redirect the delete (this matters
	// under sudo). The checks prove the handles are the real directories.
	filesRoot, err := openTrashDir(filesDir)
	if err != nil {
		return fmt.Errorf("%s: %w", a.ID, err)
	}
	defer filesRoot.Close()
	infoRoot, err := openTrashDir(infoDir)
	if err != nil {
		return fmt.Errorf("%s: %w", a.ID, err)
	}
	defer infoRoot.Close()
	if _, err := checkTrashDirs(t.d.FS, home); err != nil {
		return fmt.Errorf("%s: %w", a.ID, err)
	}

	// Right before deleting: the .trashinfo is still a regular file with
	// the same DeletionDate, and the item is still old enough.
	infoName := it.name + trashInfoSuffix
	st, err := infoRoot.Lstat(infoName)
	if err != nil {
		return changed(a.ID)
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("%s: %s is not a regular file", a.ID, printable(it.info))
	}
	data, err := infoRoot.ReadFile(infoName)
	if err != nil {
		return err
	}
	now, err := parseTrashInfo(data)
	if err != nil || now.RawDate != it.RawDate {
		return changed(a.ID)
	}
	if age := t.d.now().Sub(now.Deleted); age < t.o.TrashOlderThan {
		return fmt.Errorf("%s: deleted only %s ago, keeping it", a.ID, units.FormatAge(age))
	}
	if _, err := filesRoot.Lstat(it.name); err != nil {
		return changed(a.ID)
	}
	owner, err := fsize.OwnerOf(home)
	if err != nil {
		return err
	}
	if err := fsize.SafeToRemove(it.file, owner); err != nil { // no drive mounted inside
		return fmt.Errorf("%s: %w", a.ID, err)
	}
	// RemoveAll never follows a symlink: a trashed link is removed, not
	// what it points to. The item goes first, so a failure leaves the
	// .trashinfo describing what is still there.
	if err := filesRoot.RemoveAll(it.name); err != nil {
		return err
	}
	return infoRoot.Remove(infoName)
}

// openTrashDir opens dir as an os.Root (a handle that keeps every
// operation inside that directory) and checks that what was opened is the
// real directory now at that path, not something reached through a
// symlink. checkTrashDirs then checks the parents.
func openTrashDir(dir string) (*os.Root, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	opened, err := root.Stat(".")
	if err == nil {
		var here fs.FileInfo
		here, err = os.Lstat(dir)
		if err == nil && (!here.IsDir() || !os.SameFile(opened, here)) {
			err = fmt.Errorf("%s is not a plain directory", dir)
		}
	}
	if err != nil {
		_ = root.Close() // read-only handle: nothing to lose on close
		return nil, err
	}
	return root, nil
}
