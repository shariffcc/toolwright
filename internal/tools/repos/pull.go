package repos

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/platform"
)

// PlanPull builds a plan with one `git pull --ff-only` action per repo.
// Repos where a pull could lose work or cannot fast-forward are listed as
// blocked with the reason, so the user sees why they were left alone.
//
// A clean repo with an upstream is runnable even when Behind is 0: without
// --fetch the count may be stale, and pull fetches before merging anyway.
// Building the plan runs nothing.
func PlanPull(repos []Repo) confirm.Plan {
	plan := confirm.Plan{Tool: "repos", Actions: []confirm.Action{}}
	seen := map[string]bool{}
	for _, r := range repos {
		a := confirm.Action{
			ID:          confirm.ID("repos", "pull", r.Path),
			Kind:        confirm.KindExec,
			Target:      r.Path,
			Description: pullDescription(r),
			Blocked:     blockedReason(r),
		}
		// confirm.ID maps unusual characters to '-', so two odd paths could
		// collide ("/a/b c" and "/a/b-c"); keep IDs unique for Validate.
		for i := 2; seen[a.ID]; i++ {
			a.ID = confirm.ID("repos", "pull", r.Path, strconv.Itoa(i))
		}
		seen[a.ID] = true
		plan.Actions = append(plan.Actions, a)
	}
	plan.Summary = fmt.Sprintf("fast-forward %d of %d repo(s)", len(plan.Runnable()), len(plan.Actions))
	return plan
}

func pullDescription(r Repo) string {
	switch {
	case r.Behind > 0:
		return fmt.Sprintf("git pull --ff-only in %s (%d behind)", r.Name, r.Behind)
	case r.Upstream != "":
		return fmt.Sprintf("git pull --ff-only in %s (up to date at last fetch)", r.Name)
	default:
		return "git pull --ff-only in " + r.Name
	}
}

// blockedReason returns why pulling r is unsafe or impossible, or "".
func blockedReason(r Repo) string {
	switch {
	case r.Error != "":
		return "cannot read repo: " + r.Error
	case r.Dirty > 0:
		return fmt.Sprintf("uncommitted changes (%d files): commit or stash first", r.Dirty)
	case r.Detached:
		return "detached HEAD: not on a branch"
	case r.Upstream == "":
		return "no upstream branch to pull from"
	case r.UpstreamGone:
		return "upstream branch " + r.Upstream + " no longer exists"
	case r.Ahead > 0 && r.Behind > 0:
		return fmt.Sprintf("diverged (%d ahead, %d behind): needs a merge or rebase", r.Ahead, r.Behind)
	}
	return ""
}

// PullExecutor returns the confirm.Executor that runs the actions of
// PlanPull. Just before pulling it inspects the repo again: if it became
// dirty or switched branch since the plan was shown, it refuses instead of
// acting on stale information.
func PullExecutor(run platform.Runner) confirm.Executor {
	return func(ctx context.Context, a confirm.Action) error {
		r := Inspect(ctx, run, a.Target)
		if why := blockedReason(r); why != "" {
			return errors.New("not pulled: " + why)
		}
		// --ff-only never creates a merge commit and fails instead of
		// rewriting anything when local and remote have diverged.
		// --no-rebase stops a user's pull.rebase=true from turning this into
		// a rebase of local commits (older git let that config win).
		if _, err := run.Output(ctx, netGit(a.Target, "pull", "--ff-only", "--no-rebase", "--quiet")); err != nil {
			return fmt.Errorf("git pull failed: %w", gitErr(err))
		}
		return nil
	}
}
