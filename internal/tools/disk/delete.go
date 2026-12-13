package disk

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/fsize"
	"github.com/shariffcc/toolwright/internal/units"
)

// deleteIDPrefix starts every disk action ID: disk.delete.<path>.
const deleteIDPrefix = "disk.delete."

// PlanDelete builds the plan to delete the chosen directories. Only paths
// listed in the report (Largest or Hogs) can be deleted; anything else, and
// "/", the scan root, the home directory or a directory containing it, is
// shown as Blocked and never run.
//
// It only builds the plan: nothing is touched until the confirm flow passes
// the approved actions to Executor.
func PlanDelete(paths []string, scanned Report) confirm.Plan {
	known := scanned.known()
	plan := confirm.Plan{Tool: "disk", Actions: []confirm.Action{}}
	ids := map[string]bool{}
	seen := map[string]bool{}
	for _, raw := range paths {
		p := filepath.Clean(raw)
		if seen[p] {
			continue
		}
		seen[p] = true

		// confirm.ID squashes case and punctuation, so two different paths
		// can collide; a short hash of the path keeps IDs unique.
		id := confirm.ID("disk", "delete", p)
		if ids[id] {
			sum := sha256.Sum256([]byte(p))
			id += "-" + hex.EncodeToString(sum[:4])
		}
		ids[id] = true

		a := confirm.Action{
			ID:          id,
			Kind:        confirm.KindDelete,
			Target:      p,
			Description: "Delete " + tilde(scanned.Home, p),
			Blocked:     scanned.refuse(p, known),
		}
		if k, ok := known[p]; ok {
			a.Bytes = k.bytes
			if k.kind != "" {
				a.Description += fmt.Sprintf(" (%s, unchanged for %s)", k.kind, units.FormatAge(k.age))
			}
		}
		plan.Actions = append(plan.Actions, a)
	}
	// Deleting a directory and something inside it would count the inner
	// one twice (or fail on it), so the inner one is blocked.
	for i := range plan.Actions {
		inner := &plan.Actions[i]
		if inner.Blocked != "" {
			continue
		}
		for _, outer := range plan.Actions {
			if outer.Blocked == "" && fsize.Within(outer.Target, inner.Target) {
				inner.Blocked = "inside " + tilde(scanned.Home, outer.Target) + ", which is also selected"
				break
			}
		}
	}
	plan.Summary = fmt.Sprintf("delete %d director(ies)", len(plan.Runnable()))
	return plan
}

// knownDir is a deletable directory from the report.
type knownDir struct {
	bytes int64
	kind  string // hog kind, "" for a Largest entry
	age   time.Duration
}

// known indexes the report's directories by path.
func (r Report) known() map[string]knownDir {
	m := make(map[string]knownDir, len(r.Largest)+len(r.Hogs))
	for _, e := range r.Largest {
		m[e.Path] = knownDir{bytes: e.Bytes}
	}
	for _, h := range r.Hogs {
		m[h.Path] = knownDir{bytes: h.Bytes, kind: h.Kind, age: time.Duration(h.AgeSeconds) * time.Second}
	}
	return m
}

// refuse returns why p must not be deleted, or "" if it may be.
//
// The rules, in order: never "/", the scanned directory, the home
// directory or anything containing it (home is compared both as given and
// symlink-resolved). Inside home, anything from the report may go. Outside
// home, system directories are refused outright and only space hogs
// (node_modules, target, .venv...) may be deleted: `sudo tw disk /` must
// never offer /usr or /var/lib/docker. Each thing has one delete path, and
// for system data that is `tw clean`.
func (r Report) refuse(p string, known map[string]knownDir) string {
	if r.Home == "" || r.Path == "" {
		return "scan report is incomplete (no home or scan path)" // fail closed
	}
	if !filepath.IsAbs(p) || p == "/" {
		return "refusing to delete " + p
	}
	if p == r.Path {
		return "is the scanned directory itself"
	}
	homes := []string{filepath.Clean(r.Home), ResolveHome(r.Home)}
	underHome := false
	for _, h := range homes {
		switch {
		case p == h:
			return "is your home directory"
		case fsize.Within(p, h):
			return "contains your home directory"
		case fsize.Within(h, p):
			underHome = true
		}
	}
	k, ok := known[p]
	if !ok {
		return "not in the scan report"
	}
	if underHome {
		return ""
	}
	if why := systemPath(p); why != "" {
		return why
	}
	if k.kind == "" {
		return "outside your home directory: only space hogs can be deleted here"
	}
	return ""
}

// systemTrees are never deleted from (outside the user's home).
var systemTrees = []string{
	"/bin", "/boot", "/dev", "/etc", "/lib", "/lib32", "/lib64", "/libx32", "/proc",
	"/root", "/run", "/sbin", "/snap", "/sys", "/usr", "/var",
}

// mountParents and their direct children are refused: they are other users'
// homes and mount points for disks and shares (/home/bob, /mnt/data).
var mountParents = []string{"/home", "/media", "/mnt", "/opt", "/srv", "/tmp"}

// systemPath returns why p is a protected system location, or "".
func systemPath(p string) string {
	for _, t := range systemTrees {
		if p == t || fsize.Within(t, p) {
			return "system directory (" + t + "): not deleted by tw disk"
		}
	}
	for _, m := range mountParents {
		if p == m || filepath.Dir(p) == m {
			return "top-level directory or mount point: not deleted by tw disk"
		}
	}
	return ""
}

// Executor deletes approved directories with d.FS.RemoveAll. It re-checks
// every action against the report (plans are JSON and may come from
// outside) and refuses a path that is no longer a real directory, e.g.
// replaced by a symlink since the scan.
func Executor(d Deps, scanned Report) confirm.Executor {
	known := scanned.known()
	return func(_ context.Context, a confirm.Action) error {
		p := filepath.Clean(a.Target)
		if a.Kind != confirm.KindDelete || !strings.HasPrefix(a.ID, deleteIDPrefix) {
			return fmt.Errorf("%s: not a disk delete action", a.ID)
		}
		if why := scanned.refuse(p, known); why != "" {
			return fmt.Errorf("%s: %s", p, why)
		}
		// The path must still be what was scanned: no symlink anywhere in
		// it (EvalSymlinks changes nothing for a link-free path) and a
		// directory at the end.
		resolved, err := filepath.EvalSymlinks(p)
		if err != nil {
			return err
		}
		if resolved != p {
			return fmt.Errorf("%s: refusing to delete: the path now goes through a symlink", p)
		}
		info, err := d.FS.Lstat(p)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("%s: refusing to delete: not a directory", p)
		}
		// No mounted drive or share inside, and no parent another user
		// could swap for a symlink between this check and the delete.
		owner, err := fsize.OwnerOf(scanned.Home)
		if err != nil {
			return err
		}
		if err := fsize.SafeToRemove(p, owner); err != nil {
			return err
		}
		return d.FS.RemoveAll(p)
	}
}
