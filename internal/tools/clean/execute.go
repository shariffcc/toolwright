package clean

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/fsize"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/units"
)

// Executor returns the function that performs approved clean actions. Pass
// the same Deps and Options that Build got.
//
// It never runs an action's Target as a command: plans are JSON and may come
// back from outside (the future MCP flow). Instead it rebuilds the command
// from the action ID. For apt removals and snap revisions it re-reads the
// current state (read-only) and refuses if what would run differs from what
// was previewed, so the user always gets exactly what they approved and apt
// always decides which packages go.
func Executor(d Deps, o Options) confirm.Executor {
	o = o.withDefaults()
	cats, catsErr := o.Selected()

	// Fresh state is read once per Executor, on first use.
	var (
		aptOnce  sync.Once
		lists    aptLists
		listsErr error
		snapOnce sync.Once
		snaps    []snapRev
		snapsErr error
	)

	return func(ctx context.Context, a confirm.Action) error {
		if catsErr != nil {
			return catsErr
		}
		id := a.ID
		switch {
		case id == idAptCache:
			return runSystem(ctx, d, a, aptCleanCmd())

		case id == idJournal:
			return runSystem(ctx, d, a, journalCmd(o.JournalKeep))

		case id == idAutoremove || id == idPackages || id == idKernels:
			aptOnce.Do(func() { lists, listsErr = readAptLists(ctx, d.Runner) })
			if listsErr != nil {
				return listsErr
			}
			for _, ar := range autoremoveActions(lists, cats) {
				// The description lists the packages, so comparing it
				// catches a changed list even for plain "autoremove".
				if ar.action.ID == id && ar.action.Description == a.Description {
					if id != idAutoremove { // `remove <list>`: check apt removes nothing more
						want := lists.packages
						if id == idKernels {
							want = lists.kernels
						}
						if err := verifyRemoval(ctx, d.Runner, ar.cmd, want); err != nil {
							return err
						}
					}
					return runSystem(ctx, d, a, ar.cmd)
				}
			}
			return changed(id)

		case strings.HasPrefix(id, snapIDPrefix):
			snapOnce.Do(func() { snaps, snapsErr = readDisabledSnaps(ctx, d.Runner) })
			if snapsErr != nil {
				return snapsErr
			}
			for _, s := range snaps {
				if s.id() == id {
					return runSystem(ctx, d, a, s.cmd())
				}
			}
			return changed(id) // no longer a disabled revision

		case strings.HasPrefix(id, "clean.docker."):
			return pruneDocker(ctx, d, o, a)

		case strings.HasPrefix(id, nodeModulesIDPrefix):
			return deleteNodeModules(d, o, a)

		case strings.HasPrefix(id, cacheIDPrefix):
			return deleteCache(d, a)
		}
		return fmt.Errorf("unknown clean action %q", id)
	}
}

func changed(id string) error {
	return fmt.Errorf("%s: changed since the preview, re-run tw clean", id)
}

// runSystem runs a root-only command after checking it is what the plan
// showed.
func runSystem(ctx context.Context, d Deps, a confirm.Action, cmd platform.Cmd) error {
	if a.Kind != confirm.KindExec || a.Target != cmd.String() {
		return changed(a.ID)
	}
	if !d.Identity.IsRoot {
		return apperr.New(apperr.CodePermissionDenied, "%s needs sudo", a.ID)
	}
	_, err := d.Runner.Output(ctx, cmd)
	return err
}

// pruneDocker calls the docker API for one docker action.
func pruneDocker(ctx context.Context, d Deps, o Options, a confirm.Action) error {
	if d.Docker == nil {
		return errors.New("docker is not available")
	}
	// The action must be exactly what Build produces for this ID: plans are
	// JSON and may come back from outside.
	want := map[string]string{
		idDockerContainers: "docker container prune",
		idDockerImages:     "docker image prune",
		idDockerBuildCache: "docker builder prune",
		idDockerVolumes:    "docker volume prune",
	}
	if t, ok := want[a.ID]; !ok || a.Kind != confirm.KindExec || a.Target != t {
		return fmt.Errorf("%s: not a docker prune action", a.ID)
	}
	var err error
	switch a.ID {
	case idDockerContainers:
		_, err = d.Docker.PruneContainers(ctx)
	case idDockerImages:
		_, err = d.Docker.PruneImages(ctx, true) // dangling only, never all unused
	case idDockerBuildCache:
		_, err = d.Docker.PruneBuildCache(ctx)
	case idDockerVolumes:
		if !o.DockerVolumes {
			return errors.New("pruning docker volumes is opt-in (clean.docker_volumes = true)")
		}
		_, err = d.Docker.PruneVolumes(ctx)
	default:
		return fmt.Errorf("unknown clean action %q", a.ID)
	}
	return err
}

// deleteNodeModules removes a node_modules dir after re-checking that it is
// one Build could have planned: named node_modules, inside a project root,
// a real directory, and not reached through a symlink.
func deleteNodeModules(d Deps, o Options, a confirm.Action) error {
	p := filepath.Clean(a.Target)
	if a.Kind != confirm.KindDelete || !filepath.IsAbs(p) || filepath.Base(p) != "node_modules" {
		return fmt.Errorf("%s: refusing to delete %q: not a node_modules directory", a.ID, a.Target)
	}
	inRoot := false
	for _, root := range d.projectRoots(o.ProjectRoots) {
		if within(root, p) {
			inRoot = true
			break
		}
	}
	if !inRoot {
		return fmt.Errorf("%s: refusing to delete %q: not under a project root", a.ID, p)
	}
	if parent, err := filepath.EvalSymlinks(filepath.Dir(p)); err != nil || parent != filepath.Dir(p) {
		return fmt.Errorf("%s: refusing to delete %q: its path goes through a symlink", a.ID, p)
	}
	// Re-check the age: it may have been used since the preview, or the plan
	// may not come from Build at all.
	if age := d.now().Sub(lastUsed(d.FS, p)); age < o.NodeModulesOlderThan {
		return fmt.Errorf("%s: %s was used %s ago, keeping it", a.ID, p, units.FormatAge(age))
	}
	return removeDir(d, a.ID, p)
}

// deleteCache removes one of the known user caches, and nothing else.
func deleteCache(d Deps, a confirm.Action) error {
	want, ok := cachePaths(d.Identity.Home)[a.ID]
	if a.Kind != confirm.KindDelete || !ok || d.Identity.Home == "" || filepath.Clean(a.Target) != want {
		return fmt.Errorf("%s: refusing to delete %q: not a known cache directory", a.ID, a.Target)
	}
	return removeDir(d, a.ID, want)
}

// removeDir deletes a directory tree, refusing symlinks (Lstat does not
// follow them, so a link shows up as "not a directory"), directories with a
// drive or share mounted inside, and paths whose parents another user could
// swap (see fsize.SafeToRemove).
func removeDir(d Deps, id, p string) error {
	info, err := d.FS.Lstat(p)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s: refusing to delete %q: not a directory", id, p)
	}
	owner, err := fsize.OwnerOf(d.Identity.Home)
	if err != nil {
		return err
	}
	if err := fsize.SafeToRemove(p, owner); err != nil {
		return fmt.Errorf("%s: %w", id, err)
	}
	return d.FS.RemoveAll(p)
}

// within reports whether p is strictly inside dir.
func within(dir, p string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, "../")
}
