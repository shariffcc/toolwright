package cli

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/tools/repos"
	"github.com/shariffcc/toolwright/internal/units"
)

// reposFlags are shared by `tw repos` and `tw repos pull`.
type reposFlags struct {
	dirty bool
	fetch bool
	depth int
}

func newReposCmd(a *app) *cobra.Command {
	var f reposFlags
	cmd := &cobra.Command{
		Use:   "repos [dir...]",
		Short: "Status of every git repo under your project roots",
		Long: "Find git repositories (default: [general] project_roots in the config) and\n" +
			"show branch, dirty files, ahead/behind, unpushed commits, stashes and the\n" +
			"age of the last commit. Offline by default: ahead/behind uses the last\n" +
			"fetched state; --fetch runs `git fetch` first.",
		Example: "  tw repos\n  tw repos ~/work --dirty\n  tw repos --fetch\n  tw repos pull --dry-run\n  tw repos prune --dry-run",
		RunE: func(cmd *cobra.Command, args []string) error {
			rep, err := a.scanRepos(cmd.Context(), args, f)
			if err != nil {
				return err
			}
			return a.emit(result{
				Data:     rep,
				Warnings: rep.Warnings,
				Human:    func(r *output.Renderer) { renderRepos(r, rep, f.dirty, time.Now()) },
			})
		},
	}
	cmd.Flags().BoolVar(&f.dirty, "dirty", false, "show only repos that need attention")
	cmd.Flags().BoolVar(&f.fetch, "fetch", false, "run `git fetch` in each repo first (uses the network)")
	cmd.Flags().IntVar(&f.depth, "depth", repos.DefaultMaxDepth, "how many directory levels to search below each root")
	cmd.AddCommand(newReposPullCmd(a), newReposPruneCmd(a))
	return cmd
}

func newReposPullCmd(a *app) *cobra.Command {
	var f reposFlags
	cmd := &cobra.Command{
		Use:   "pull [dir...]",
		Short: "Fast-forward pull every clean repo (with confirmation)",
		Long: "Run `git pull --ff-only` in every repo that is clean, on a branch and has\n" +
			"an upstream. Dirty, detached, diverged or upstream-less repos are listed\n" +
			"as blocked and never touched.",
		Example: "  tw repos pull --dry-run\n  tw repos pull ~/work --yes",
		RunE: func(cmd *cobra.Command, args []string) error {
			f.dirty = false // a filtered list would hide clean repos that may be behind
			rep, err := a.scanRepos(cmd.Context(), args, f)
			if err != nil {
				return err
			}
			for _, w := range rep.Warnings {
				a.out.Warn("%s", w)
			}
			return a.runPlan(cmd.Context(), repos.PlanPull(rep.Repos), repos.PullExecutor(a.runner), true)
		},
	}
	cmd.Flags().BoolVar(&f.fetch, "fetch", false, "run `git fetch` first so the preview is up to date")
	cmd.Flags().IntVar(&f.depth, "depth", repos.DefaultMaxDepth, "how many directory levels to search below each root")
	return cmd
}

func newReposPruneCmd(a *app) *cobra.Command {
	var f reposFlags
	cmd := &cobra.Command{
		Use:   "prune [dir...]",
		Short: "Delete local branches already merged into the default branch (with confirmation)",
		Long: "Delete local branches that are fully merged into each repo's default branch\n" +
			"(origin/HEAD, else main, else master) with `git branch -d`, never -D. The\n" +
			"current branch, the default branch and [repos] protected_branches are never\n" +
			"deleted. Branches whose upstream is gone but that are not merged are shown\n" +
			"blocked. Works from local refs (offline); --fetch runs `git fetch` first.\n" +
			"Remote branches are never touched.",
		Example: "  tw repos prune --dry-run\n  tw repos prune ~/work --yes\n  tw repos prune --fetch",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := a.config()
			if err != nil {
				return err
			}
			roots, fromDefaults, err := a.reposRoots(args)
			if err != nil {
				return err
			}
			msg := "reading branches"
			if f.fetch {
				msg = "fetching and reading branches"
			}
			stop := a.out.Spinner(msg)
			pp, err := repos.PlanPrune(cmd.Context(), repos.Deps{FS: a.fs, Runner: a.runner}, repos.PruneOptions{
				Roots: roots, MaxDepth: f.depth, Fetch: f.fetch, Protected: cfg.Repos.ProtectedBranches,
			})
			stop()
			if err != nil {
				return err
			}
			for _, w := range reposRootWarnings(pp.Warnings, roots, fromDefaults, pp.Repos) {
				a.out.Warn("%s", w)
			}
			return a.runPlan(cmd.Context(), pp.Plan, pp.Run, true)
		},
	}
	cmd.Flags().BoolVar(&f.fetch, "fetch", false, "run `git fetch` first (uses the network)")
	cmd.Flags().IntVar(&f.depth, "depth", repos.DefaultMaxDepth, "how many directory levels to search below each root")
	return cmd
}

// scanRepos resolves the roots (arguments, else config) and scans them.
func (a *app) scanRepos(ctx context.Context, args []string, f reposFlags) (repos.Report, error) {
	roots, fromDefaults, err := a.reposRoots(args)
	if err != nil {
		return repos.Report{}, err
	}

	msg := "scanning repositories"
	if f.fetch {
		msg = "fetching and scanning repositories"
	}
	stop := a.out.Spinner(msg)
	rep, err := repos.Scan(ctx, repos.Deps{FS: a.fs, Runner: a.runner}, repos.Options{
		Roots: roots, MaxDepth: f.depth, Dirty: f.dirty, Fetch: f.fetch,
	})
	stop()
	if err != nil {
		return rep, err
	}
	rep.Warnings = reposRootWarnings(rep.Warnings, roots, fromDefaults, rep.Counts.Total)
	return rep, nil
}

// reposRoots returns the directories to search: the arguments, else the
// configured project roots (fromDefaults is true when those are the
// built-in defaults, not the user's choice). "~" is expanded.
func (a *app) reposRoots(args []string) (roots []string, fromDefaults bool, err error) {
	roots = args
	if len(roots) == 0 {
		cfg, err := a.config()
		if err != nil {
			return nil, false, err
		}
		roots = cfg.General.ProjectRoots
		// Built-in defaults (~/projects, ~/code, ~/src) usually don't all
		// exist; only complain about roots the user actually chose.
		fromDefaults = !a.cfgSrc.Exists
	}
	roots = slices.Clone(roots) // don't modify the config or args slice
	for i, r := range roots {
		roots[i] = a.id.ExpandHome(r)
	}
	return roots, fromDefaults, nil
}

// reposRootWarnings drops "does not exist" warnings for built-in default
// roots and explains an empty result.
func reposRootWarnings(warnings, roots []string, fromDefaults bool, found int) []string {
	if fromDefaults {
		kept := warnings[:0]
		for _, w := range warnings {
			if !strings.HasSuffix(w, "does not exist") {
				kept = append(kept, w)
			}
		}
		warnings = kept
	}
	if found == 0 {
		warnings = append(warnings, fmt.Sprintf("no git repositories found under %s (pass a directory or set project_roots with `tw config edit`)",
			strings.Join(roots, ", ")))
	}
	return warnings
}

func renderRepos(r *output.Renderer, rep repos.Report, dirtyOnly bool, now time.Time) {
	if len(rep.Repos) > 0 {
		rows := make([][]string, 0, len(rep.Repos))
		for _, repo := range rep.Repos {
			rows = append(rows, repoRow(r, repo, now))
		}
		r.Table(output.Table{
			Headers: []string{"Repo", "Branch", "Dirty", "Ahead", "Behind", "Unpushed", "Stash", "Last commit", "Status"},
			Rows:    rows,
		})
	}
	c := rep.Counts
	switch {
	case c.Total == 0:
		return // the warning explains
	case dirtyOnly && len(rep.Repos) == 0:
		r.Success("all %d repo(s) are clean and in sync", c.Total)
	default:
		r.Line("%d repo(s), %d need attention", c.Total, c.NeedsAttention)
	}
}

func repoRow(r *output.Renderer, repo repos.Repo, now time.Time) []string {
	branch := repo.Branch
	if repo.Detached {
		branch = "(detached)"
	}
	dirty := strconv.Itoa(repo.Dirty)
	if repo.Untracked > 0 {
		dirty = fmt.Sprintf("%d (%d new)", repo.Dirty, repo.Untracked)
	}
	last := "-"
	if repo.LastCommit != nil {
		last = units.FormatAge(now.Sub(*repo.LastCommit)) + " ago"
	}

	status := r.Status(output.LevelOK, "ok")
	switch {
	case repo.Error != "":
		status = r.Status(output.LevelBad, repo.Error)
	case len(repo.Reasons) > 0:
		status = r.Status(output.LevelWarn, strings.Join(repo.Reasons, ", "))
	}
	return []string{
		repo.Name, dash(branch), zeroDash(repo.Dirty, dirty), zeroDash(repo.Ahead, strconv.Itoa(repo.Ahead)),
		zeroDash(repo.Behind, strconv.Itoa(repo.Behind)), zeroDash(repo.Unpushed, strconv.Itoa(repo.Unpushed)),
		zeroDash(repo.Stashes, strconv.Itoa(repo.Stashes)), last, status,
	}
}

// zeroDash shows "-" instead of a zero count, so non-zero numbers stand out.
func zeroDash(n int, s string) string {
	if n == 0 {
		return "-"
	}
	return s
}
