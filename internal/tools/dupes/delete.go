package dupes

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/fsize"
)

// planned links an action back to its group.
type planned struct {
	action confirm.Action
	group  int // index in Report.Groups
	file   int // index in the group's Files
}

// deletions lists one opt-in delete per extra copy. The copy to keep
// (Files[0]) is never in the list. IDs are confirm.ID("dupes", "delete",
// path); two paths that clean up to the same ID (confirm.ID drops non-ASCII
// letters) get a short hash suffix, so the plan stays valid.
func deletions(rep Report) []planned {
	taken := map[string]bool{}
	var out []planned
	for gi, g := range rep.Groups {
		keeper := g.Files[0].Path
		for fi, f := range g.Files {
			if fi == 0 {
				continue // the copy to keep
			}
			id := confirm.ID("dupes", "delete", f.Path)
			if taken[id] {
				sum := sha256.Sum256([]byte(f.Path))
				id += "-" + hex.EncodeToString(sum[:4])
			}
			taken[id] = true
			out = append(out, planned{group: gi, file: fi, action: confirm.Action{
				ID:          id,
				Kind:        confirm.KindDelete,
				Target:      f.Path,
				Description: "Delete duplicate of " + tilde(rep.Home, keeper), // tilde also escapes control characters
				Bytes:       g.Size,
				// Opt-in: starts unpicked, and --yes never deletes it.
				OptIn: true,
			}})
		}
	}
	return out
}

// PlanDelete builds the plan for deleting extra copies. Every action is
// opt-in: the user picks copies in the interactive picker.
func PlanDelete(rep Report) confirm.Plan {
	p := confirm.Plan{Tool: "dupes", Summary: "no duplicates", Actions: []confirm.Action{}}
	for _, d := range deletions(rep) {
		p.Actions = append(p.Actions, d.action)
	}
	if len(p.Actions) > 0 {
		p.Summary = fmt.Sprintf("delete extra copies (%d in %d groups; pick them, none is preselected)",
			len(p.Actions), len(rep.Groups))
	}
	return p
}

// Executor deletes approved copies. It only accepts actions that
// PlanDelete(rep) produces, and right before each delete it hashes the
// target again and checks the copy being kept: if either changed, or the
// kept copy is gone, nothing is deleted. The kept copy is fully hashed once
// per group; before each later delete in that group a cheap check (same
// inode, size and modification time as when it was hashed) must pass, or it
// is hashed again. The kept copy itself is never deleted, so a
// group always keeps at least one copy.
func Executor(d Deps, rep Report) confirm.Executor {
	byID := map[string]planned{}
	for _, p := range deletions(rep) {
		byID[p.action.ID] = p
	}
	var (
		mu      sync.Mutex
		removed = map[int]int{} // group index -> copies deleted so far
		// group index -> the kept copy's Lstat when it was last hashed
		keeperOK = map[int]fs.FileInfo{}
	)
	return func(ctx context.Context, a confirm.Action) error {
		mu.Lock()
		defer mu.Unlock()

		p, ok := byID[a.ID]
		if !ok || a.Kind != confirm.KindDelete || filepath.Clean(a.Target) != p.action.Target {
			return fmt.Errorf("%s: refusing to delete %q: not a duplicate from this scan", a.ID, a.Target)
		}
		g := rep.Groups[p.group]
		targetFile, keeperFile := g.Files[p.file], g.Files[0]
		target, keeper := targetFile.Path, keeperFile.Path
		if target == keeper || p.file == 0 {
			return fmt.Errorf("%s: refusing to delete %s: it is the copy to keep", a.ID, target)
		}
		if removed[p.group]+1 >= len(g.Files) {
			return fmt.Errorf("%s: refusing to delete %s: it would be the last copy", a.ID, target)
		}

		// The kept copy first: if it is gone or different, this copy may
		// now be the only one left.
		if !unchangedSince(keeperFile, keeperOK[p.group]) {
			delete(keeperOK, p.group)
			info, err := sameContent(ctx, keeperFile, g)
			if errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("%s: the kept copy %s is gone, keeping this one", a.ID, Printable(keeper))
			}
			if err != nil {
				return fmt.Errorf("%s: the kept copy %s %w, keeping this one", a.ID, Printable(keeper), err)
			}
			keeperOK[p.group] = info
		}
		if _, err := sameContent(ctx, targetFile, g); err != nil {
			return fmt.Errorf("%s: %s %w, not deleting it", a.ID, Printable(target), err)
		}

		// Under sudo: no parent directory another user could swap to
		// redirect the delete (see fsize.SafeToRemove).
		var owners []uint32
		if d.Identity.Home != "" {
			if uid, err := fsize.OwnerOf(d.Identity.Home); err == nil {
				owners = append(owners, uid)
			}
		}
		if err := fsize.SafeToRemove(target, owners...); err != nil {
			return fmt.Errorf("%s: %w", a.ID, err)
		}
		// os.Remove, not RemoveAll: it deletes one file (or the link
		// itself), and fails on a directory instead of emptying it.
		if err := os.Remove(target); err != nil {
			return err
		}
		removed[p.group]++
		return nil
	}
}

// sameContent checks that f is still the very file the scan saw (same
// device and inode), a regular file (not a symlink) with the group's size
// and full SHA-256.
//
// Comparing the inode matters: Lstat and Open still follow symlinks in
// parent directories. If a folder holding a copy were replaced by a link to
// the kept copy's folder, both paths would read the kept file and the
// "copy" delete would remove the last one. The scan-time inode catches it.
//
// It returns the file's Lstat info, for unchangedSince.
func sameContent(ctx context.Context, f File, g Group) (fs.FileInfo, error) {
	want := fileKey{f.dev, f.ino}
	if want == (fileKey{}) {
		return nil, errors.New("has no scan identity (not from this scan)")
	}
	info, err := os.Lstat(f.Path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("is no longer a regular file")
	}
	if devIno(info) != want {
		return nil, errChanged // a different file now sits at this path
	}
	sum, err := hashFile(ctx, f.Path, -1, g.Size, want)
	if errors.Is(err, errChanged) || (err == nil && sum != g.SHA256) {
		return nil, errChanged
	}
	if err != nil {
		return nil, err
	}
	return info, nil
}

// unchangedSince is the cheap re-check of a kept copy already hashed in
// this run: still a regular file with the scanned inode, and the same size
// and modification time as when it was hashed. prev nil means not hashed.
func unchangedSince(f File, prev fs.FileInfo) bool {
	if prev == nil {
		return false
	}
	info, err := os.Lstat(f.Path)
	return err == nil && info.Mode().IsRegular() &&
		devIno(info) == (fileKey{f.dev, f.ino}) &&
		info.Size() == prev.Size() && info.ModTime().Equal(prev.ModTime())
}
