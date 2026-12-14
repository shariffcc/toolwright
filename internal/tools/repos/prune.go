package repos

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/platform"
)

// Blocked reasons of PlanPrune actions.
const (
	PruneNotMerged = "not merged: delete it yourself"
	PruneCurrent   = "current branch: switch to another branch first"
	PruneProtected = "protected ([repos] protected_branches)"
	// PruneWorktree is followed by the worktree's path.
	PruneWorktree = "checked out in worktree "
)

// PruneOptions configure PlanPrune.
type PruneOptions struct {
	Roots    []string // absolute directories to search
	MaxDepth int      // 0 = DefaultMaxDepth
	// Fetch runs a plain `git fetch` in each repo first. Off by default:
	// prune works from the refs already on disk.
	Fetch        bool
	FetchTimeout time.Duration // per-repo limit for git fetch; 0 = 60s
	// Protected branches are never deleted (cfg.Repos.ProtectedBranches).
	// The current branch and the repo's default branch never are either.
	Protected []string
}

// pruneTarget is what the executor needs for one action. It is kept in a
// map by action ID instead of being parsed back out of Action.Target.
type pruneTarget struct {
	path, branch string
}

// PrunePlan is what PlanPrune returns.
type PrunePlan struct {
	Plan     confirm.Plan
	Run      confirm.Executor // carries out Plan's actions
	Warnings []string         // missing roots, unreadable repos, failed fetches
	Repos    int              // repositories found under the roots
}

// PlanPrune finds the repos under the roots and plans one `git branch -d`
// per local branch that is already merged into the repo's default branch.
// Branches whose upstream is gone but that are not merged are listed as
// blocked. Other unmerged branches are work in progress and are left out.
// Building the plan only reads local refs (and fetches with o.Fetch).
func PlanPrune(ctx context.Context, d Deps, o PruneOptions) (PrunePlan, error) {
	paths, warnings, err := Find(ctx, d.FS, o.Roots, o.MaxDepth)
	if err != nil {
		return PrunePlan{}, err
	}
	if warnings == nil {
		warnings = []string{}
	}
	if o.Fetch {
		for i, ferr := range fetchAll(ctx, d.Runner, paths, o.FetchTimeout) {
			if ferr != nil {
				warnings = append(warnings, fmt.Sprintf("fetch failed in %s: %s", paths[i], ferr))
			}
		}
	}

	plan := confirm.Plan{Tool: "repos", Actions: []confirm.Action{}}
	targets := map[string]pruneTarget{}
	repoCount := 0
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return PrunePlan{}, err
		}
		st, err := readBranches(ctx, d.Runner, path)
		switch {
		case err != nil:
			warnings = append(warnings, fmt.Sprintf("%s: %s", path, err))
			continue
		case len(st.branches) == 0:
			continue // no commits yet: nothing to prune
		case st.baseRef == "":
			warnings = append(warnings, fmt.Sprintf("%s: no default branch (origin/HEAD, main or master): skipped", path))
			continue
		}
		name := filepath.Base(path)
		added := false
		for _, b := range st.branches {
			blocked, ok := st.classify(b, o.Protected)
			if !ok {
				continue
			}
			act := confirm.Action{
				ID:          confirm.ID("repos", "prune", path+":"+b.name),
				Kind:        confirm.KindExec,
				Target:      path + ":" + b.name,
				Description: fmt.Sprintf("git branch -d %s in %s (merged into %s)", b.name, name, st.baseName()),
				Blocked:     blocked,
			}
			if blocked == PruneNotMerged {
				act.Description = fmt.Sprintf("branch %s in %s (upstream gone, not merged into %s)", b.name, name, st.baseName())
			}
			// confirm.ID maps '/' and ':' to '-', so "feat/x" and "feat-x"
			// would collide; keep IDs unique for Validate.
			base := act.ID
			for i := 2; hasID(plan, act.ID); i++ {
				act.ID = base + "-" + strconv.Itoa(i)
			}
			targets[act.ID] = pruneTarget{path: path, branch: b.name}
			plan.Actions = append(plan.Actions, act)
			added = true
		}
		if added {
			repoCount++
		}
	}
	plan.Summary = fmt.Sprintf("delete %d merged branch(es) in %d repo(s)", len(plan.Runnable()), repoCount)

	exec := func(ctx context.Context, act confirm.Action) error {
		t, ok := targets[act.ID]
		if !ok {
			return fmt.Errorf("unknown action %q", act.ID)
		}
		return pruneOne(ctx, d.Runner, t, o.Protected)
	}
	return PrunePlan{Plan: plan, Run: exec, Warnings: warnings, Repos: len(paths)}, nil
}

func hasID(p confirm.Plan, id string) bool {
	return slices.ContainsFunc(p.Actions, func(a confirm.Action) bool { return a.ID == id })
}

// pruneOne re-reads the repo just before deleting: the branch must still
// exist, still be merged and still be neither current nor protected.
// `git branch -d` (never -D) is the last guard: git itself refuses a branch
// that is not merged into its upstream or HEAD.
func pruneOne(ctx context.Context, run platform.Runner, t pruneTarget, protected []string) error {
	st, err := readBranches(ctx, run, t.path)
	if err != nil {
		return fmt.Errorf("not deleted: %w", err)
	}
	if st.baseRef == "" {
		return errors.New("not deleted: no default branch any more")
	}
	i := slices.IndexFunc(st.branches, func(b branchInfo) bool { return b.name == t.branch })
	if i < 0 {
		return nil // already gone: the goal is reached
	}
	blocked, ok := st.classify(st.branches[i], protected)
	switch {
	case !ok:
		return errors.New("not deleted: no longer a merged branch")
	case blocked != "":
		return errors.New("not deleted: " + blocked)
	}
	// "--" ends the options, so a branch name can never be read as a flag.
	if _, err := run.Output(ctx, git(t.path, "branch", "-d", "--", t.branch)); err != nil {
		return fmt.Errorf("git branch -d failed: %w", gitErr(err))
	}
	return nil
}

// branchInfo is one local branch.
type branchInfo struct {
	name   string
	tip    string // commit hash
	gone   bool   // has an upstream that no longer exists
	merged bool   // reachable from the default branch
}

// branchState is what prune needs to know about one repo.
type branchState struct {
	baseRef     string // full ref of the default branch: refs/remotes/origin/main or refs/heads/main
	defaultName string // "main"
	current     string // checked-out branch, "" when detached
	// baseTips are the commits the default branch points at: the base ref
	// and, when it is a remote-tracking ref, the local branch of that name.
	baseTips []string
	// worktrees maps a branch checked out in a worktree to its path. The
	// repo's own worktree is in it too; current is checked first.
	worktrees map[string]string
	branches  []branchInfo
}

// baseName is the default branch as people write it: origin/main or main.
func (s branchState) baseName() string {
	if rest, ok := strings.CutPrefix(s.baseRef, "refs/remotes/"); ok {
		return rest
	}
	return strings.TrimPrefix(s.baseRef, "refs/heads/")
}

// classify decides what prune does with b: ok=false leaves it out of the
// plan; otherwise blocked is "" (delete it) or the reason it stays.
func (s branchState) classify(b branchInfo, protected []string) (blocked string, ok bool) {
	switch {
	case b.name == s.defaultName:
		return "", false // the default branch itself
	case !b.merged && b.gone:
		return PruneNotMerged, true
	case !b.merged:
		return "", false // work in progress
	case slices.Contains(s.baseTips, b.tip):
		// No commits of its own: a branch just created from the default
		// branch is not merged work. (A branch fast-forward merged at the
		// very tip looks the same; it shows up once the default branch
		// moves on.)
		return "", false
	case b.name == s.current:
		return PruneCurrent, true
	case s.worktrees[b.name] != "":
		return PruneWorktree + s.worktrees[b.name], true
	case slices.Contains(protected, b.name):
		return PruneProtected, true
	}
	return "", true
}

// readBranches reads the default branch, the current branch and every
// local branch with its merged and upstream-gone state. Only local refs are
// read: it never touches the network. Full ref names are used throughout,
// so a local branch literally named "origin/main" can't be confused with
// the remote-tracking one.
func readBranches(ctx context.Context, run platform.Runner, path string) (branchState, error) {
	var st branchState

	out, err := run.Output(ctx, git(path, "for-each-ref", "--format=%(refname)%09%(objectname)%09%(upstream:track)", "refs/heads"))
	if err != nil {
		return st, gitErr(err)
	}
	// Trim only newlines: TrimSpace would also eat the tab before an empty
	// last field and drop the last branch.
	for line := range strings.SplitSeq(strings.TrimRight(string(out), "\n"), "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 3 {
			continue
		}
		if name, ok := strings.CutPrefix(f[0], "refs/heads/"); ok {
			st.branches = append(st.branches, branchInfo{name: name, tip: f[1], gone: f[2] == "[gone]"})
		}
	}
	if len(st.branches) == 0 {
		return st, nil
	}

	st.baseRef, st.defaultName = defaultBranch(ctx, run, path)
	if st.baseRef == "" {
		return st, nil
	}
	for _, ref := range []string{st.baseRef, "refs/heads/" + st.defaultName} {
		if tip, ok := revParse(ctx, run, path, ref); ok {
			st.baseTips = append(st.baseTips, tip)
		}
	}
	st.worktrees = worktreeBranches(ctx, run, path)

	// A detached HEAD makes symbolic-ref fail: then no branch is current.
	if out, err := run.Output(ctx, git(path, "symbolic-ref", "--quiet", "HEAD")); err == nil {
		st.current = strings.TrimPrefix(strings.TrimSpace(string(out)), "refs/heads/")
	}

	out, err = run.Output(ctx, git(path, "for-each-ref", "--merged="+st.baseRef, "--format=%(refname)", "refs/heads"))
	if err != nil {
		return st, gitErr(err)
	}
	merged := map[string]bool{}
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		if name, ok := strings.CutPrefix(line, "refs/heads/"); ok {
			merged[name] = true
		}
	}
	for i := range st.branches {
		st.branches[i].merged = merged[st.branches[i].name]
	}
	return st, nil
}

// defaultBranch finds the branch others merge into: what origin/HEAD points
// to (set by clone or `git remote set-head`), else a local main, else
// master. It returns the full ref to compare with and the branch name, or
// "" when there is none.
func defaultBranch(ctx context.Context, run platform.Runner, path string) (ref, name string) {
	if out, err := run.Output(ctx, git(path, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD")); err == nil {
		ref = strings.TrimSpace(string(out))
		if _, ok := revParse(ctx, run, path, ref); ok {
			return ref, strings.TrimPrefix(ref, "refs/remotes/origin/")
		}
	}
	for _, n := range []string{"main", "master"} {
		if _, ok := revParse(ctx, run, path, "refs/heads/"+n); ok {
			return "refs/heads/" + n, n
		}
	}
	return "", ""
}

// revParse returns the commit ref points at; ok is false when there is none.
func revParse(ctx context.Context, run platform.Runner, path, ref string) (hash string, ok bool) {
	out, err := run.Output(ctx, git(path, "rev-parse", "--verify", "--quiet", ref+"^{commit}"))
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(out)), true
}

// worktreeBranches maps each branch checked out in a worktree of the repo
// to that worktree's path. `git branch -d` refuses those anyway; knowing
// them lets the plan show why instead of failing. An error (a git too old
// for worktrees) means none are known.
func worktreeBranches(ctx context.Context, run platform.Runner, path string) map[string]string {
	out, err := run.Output(ctx, git(path, "worktree", "list", "--porcelain"))
	if err != nil {
		return nil
	}
	return parseWorktrees(string(out))
}

// parseWorktrees reads `git worktree list --porcelain`: blocks of
// "worktree <path>", "HEAD <hash>", then "branch refs/heads/<name>" (or
// "detached"), separated by blank lines.
func parseWorktrees(out string) map[string]string {
	m := map[string]string{}
	wt := ""
	for line := range strings.SplitSeq(out, "\n") {
		if p, ok := strings.CutPrefix(line, "worktree "); ok {
			wt = p
		} else if ref, ok := strings.CutPrefix(line, "branch "); ok {
			if name, ok := strings.CutPrefix(ref, "refs/heads/"); ok && wt != "" {
				m[name] = wt
			}
		}
	}
	return m
}
