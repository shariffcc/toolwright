package env

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/confirm"
)

// HookScript is the pre-commit hook `tw env hook install` writes. It runs
// `tw env --hook`, which blocks a commit only on secrets or a tracked or
// staged env file; .env drift is printed as a warning.
//
// It prefers the `toolwright` name, because `tw` may be another program on
// systems where install.sh installed only `toolwright`. It skips (rather
// than blocks the commit) when neither is installed, so cloning the repo on
// another machine never breaks `git commit`.
const HookScript = `#!/bin/sh
# Installed by toolwright (tw env hook install).
if command -v toolwright >/dev/null 2>&1; then tw=toolwright
elif command -v tw >/dev/null 2>&1; then tw=tw
else echo "toolwright: not installed, skipping env check" >&2; exit 0
fi
exec "$tw" env --hook --quiet "$(git rev-parse --show-toplevel)"
`

// PlanHookInstall plans writing HookScript as the repo's pre-commit hook.
// An existing hook is never replaced: the plan then holds one blocked action
// that tells the user to add the check to their hook themselves.
func PlanHookInstall(ctx context.Context, d Deps, dir string) (confirm.Plan, confirm.Executor, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return confirm.Plan{}, nil, err
	}
	if _, err := d.Runner.LookPath("git"); err != nil {
		return confirm.Plan{}, nil, apperr.Usage("git is not installed")
	}
	// --git-path respects core.hooksPath (husky, lefthook...) and worktrees,
	// so we write where git will actually look.
	out, err := git(ctx, d, abs, "rev-parse", "--git-path", "hooks/pre-commit")
	if err != nil {
		if ctx.Err() != nil {
			return confirm.Plan{}, nil, ctx.Err()
		}
		return confirm.Plan{}, nil, apperr.Usage("%s is not inside a git repository (%s)", dir, firstLine(err))
	}
	hook := strings.TrimSpace(string(out))
	if !filepath.IsAbs(hook) {
		hook = filepath.Join(abs, hook) // git answers relative to -C dir
	}

	act := confirm.Action{
		ID:          confirm.ID("env", "hook", "pre-commit"),
		Kind:        confirm.KindWrite,
		Target:      hook,
		Description: "Install a pre-commit hook that runs `tw env`", // Target holds the path
	}
	exists, err := hookExists(d, hook)
	if err != nil {
		return confirm.Plan{}, nil, err
	}
	if exists {
		act.Blocked = fmt.Sprintf("a pre-commit hook already exists at %s; add `tw env --hook --quiet` to it yourself", hook)
	}
	plan := confirm.Plan{
		Tool:    "env",
		Summary: "install a git pre-commit hook that blocks commits leaking .env files or secrets",
		Actions: []confirm.Action{act},
	}

	exec := func(_ context.Context, a confirm.Action) error {
		// Re-check: another tool may have created a hook since the plan was shown.
		exists, err := hookExists(d, a.Target)
		if err != nil {
			return err
		}
		if exists {
			return fmt.Errorf("a pre-commit hook appeared at %s; not overwriting it", a.Target)
		}
		if err := d.FS.MkdirAll(filepath.Dir(a.Target), 0o755); err != nil {
			return err
		}
		// O_EXCL closes the gap between the check above and the write: a
		// hook created in between is never overwritten. 0o755: git only
		// runs hooks that are executable.
		err = d.FS.CreateExclusive(a.Target, []byte(HookScript), 0o755)
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("a pre-commit hook appeared at %s; not overwriting it", a.Target)
		}
		return err
	}
	return plan, exec, nil
}

// hookExists uses Lstat so a symlinked hook counts even if its target is
// missing: replacing it would still destroy someone's setup.
func hookExists(d Deps, path string) (bool, error) {
	_, err := d.FS.Lstat(path)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	default:
		return false, err
	}
}
