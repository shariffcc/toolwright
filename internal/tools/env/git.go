package env

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/shariffcc/toolwright/internal/platform"
)

// maxScanBytes caps the staged-file scan: secrets live in source and config
// files, not in multi-megabyte assets.
const maxScanBytes = 1 << 20

// git runs `git -c core.fsmonitor=false -C dir args...`. -C instead of
// Cmd.Dir keeps the directory visible in error messages and in FakeRunner
// keys. core.fsmonitor is turned off because a repo's own .git/config can
// name a program there, and git would run it; filters (filter.*.clean)
// still apply, exactly as when the user runs git.
func git(ctx context.Context, d Deps, dir string, args ...string) ([]byte, error) {
	full := append([]string{"-c", "core.fsmonitor=false", "-C", dir}, args...)
	return d.Runner.Output(ctx, platform.Cmd{Name: "git", Args: full})
}

// exitCode returns the exit status of a failed command, or -1 if the
// command did not run at all.
func exitCode(err error) int {
	var ce *platform.CmdError
	if errors.As(err, &ce) {
		return ce.ExitCode
	}
	return -1
}

// firstLine of git's stderr, e.g. "fatal: not a git repository ...".
func firstLine(err error) string {
	var ce *platform.CmdError
	if errors.As(err, &ce) {
		if line, _, _ := strings.Cut(strings.TrimSpace(ce.Stderr), "\n"); line != "" {
			return line
		}
	}
	return err.Error()
}

// gitChecks looks for env files that could leak through git, then scans
// what is staged for commit. Outside a work tree it returns one info finding.
func gitChecks(ctx context.Context, d Deps, dir string, envFiles []*dotenvFile) ([]Finding, error) {
	if _, err := d.Runner.LookPath("git"); err != nil {
		return []Finding{{
			Kind: KindNotGitRepo, Severity: SeverityInfo,
			Message: "git not installed: leak checks skipped", Fix: "sudo apt install git",
		}}, nil
	}
	// --show-prefix is dir relative to the top ("" at the top, "sub/" below
	// it). Using git's answer avoids comparing paths that differ only by
	// symlinks.
	out, err := git(ctx, d, dir, "rev-parse", "--show-toplevel", "--show-prefix")
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// Show git's reason: "dubious ownership" (common under sudo) is not
		// the same as "not a git repository".
		return []Finding{{
			Kind: KindNotGitRepo, Severity: SeverityInfo,
			Message: "git checks skipped: " + firstLine(err),
		}}, nil
	}
	top, prefix, _ := strings.Cut(strings.TrimRight(string(out), "\n"), "\n")

	var findings []Finding
	tracked := map[string]bool{} // file paths relative to dir
	for _, f := range envFiles {
		found, isTracked, err := leakChecks(ctx, d, dir, f.Name)
		if err != nil {
			return nil, err
		}
		tracked[f.Name] = isTracked
		findings = append(findings, found...)
	}

	staged, err := scanStaged(ctx, d, top, prefix, tracked)
	if err != nil {
		return nil, err
	}
	return append(findings, staged...), nil
}

// leakChecks reports whether one env file is tracked and whether .gitignore
// covers it.
func leakChecks(ctx context.Context, d Deps, dir, name string) ([]Finding, bool, error) {
	var out []Finding

	// --error-unmatch makes ls-files exit 1 when the file is not in the index,
	// so a newly staged .env counts as tracked too.
	_, err := git(ctx, d, dir, "ls-files", "--error-unmatch", "--", name)
	isTracked := err == nil
	switch {
	case isTracked:
		out = append(out, Finding{
			Kind: KindTracked, Severity: SeverityProblem, File: name,
			Message: name + " is tracked by git: its values are (or will be) in the history",
			Fix:     "git rm --cached " + name + "  (and rotate any secrets that were pushed)",
		})
	case exitCode(err) != 1:
		return nil, false, fmt.Errorf("git ls-files %s: %w", name, err)
	}

	// --no-index checks the .gitignore rules alone. Without it, git reports
	// every tracked file as "not ignored", even when a rule matches it.
	// Exit 0 = ignored, 1 = not ignored, anything else is a git failure.
	_, err = git(ctx, d, dir, "check-ignore", "-q", "--no-index", "--", name)
	switch {
	case err == nil:
	case exitCode(err) == 1:
		out = append(out, Finding{
			Kind: KindNotIgnored, Severity: SeverityProblem, File: name,
			Message: name + " is not git-ignored: one `git add .` would commit it",
			Fix:     "add " + name + " to .gitignore",
		})
	default:
		return nil, false, fmt.Errorf("git check-ignore %s: %w", name, err)
	}
	return out, isTracked, nil
}

// scanStaged looks at the staged version (the index, which is what a commit
// will contain) of every added or modified file. tracked lists env files in
// dir that leakChecks already reported, so they are not reported twice.
func scanStaged(ctx context.Context, d Deps, top, prefix string, tracked map[string]bool) ([]Finding, error) {
	out, err := git(ctx, d, top, "diff", "--cached", "--name-only", "-z", "--diff-filter=ACMR")
	if err != nil {
		return nil, fmt.Errorf("list staged files: %w", err)
	}

	var findings []Finding
	// -z separates names with NUL, so paths with spaces or newlines are safe.
	for _, p := range strings.Split(string(out), "\x00") {
		if p == "" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rel := relToDir(prefix, p)

		if classify(filepath.Base(p)) == RoleEnv && !tracked[rel] {
			findings = append(findings, Finding{
				Kind: KindStagedEnv, Severity: SeverityProblem, File: rel,
				Message: p + " is staged for commit",
				Fix:     "git rm --cached " + p + "  (run in " + top + ")",
			})
		}

		data, ok := stagedBlob(ctx, d, top, p)
		if !ok {
			continue
		}
		for _, h := range scanSecrets(data) {
			findings = append(findings, Finding{
				Kind: KindSecret, Severity: SeverityProblem, File: rel, Line: h.Line,
				Message: fmt.Sprintf("possible %s staged (%s)", h.Pattern, h.Preview),
				Fix:     "remove it and unstage with: git restore --staged " + p + "; rotate it if it was ever pushed",
			})
		}
	}
	return findings, nil
}

// stagedBlob returns the staged content of path, or false if it should not
// be scanned (too big, binary, or not a regular blob such as a submodule).
func stagedBlob(ctx context.Context, d Deps, top, path string) ([]byte, bool) {
	// ":0:path" names the stage-0 index entry, i.e. exactly what will be committed.
	obj := ":0:" + path
	out, err := git(ctx, d, top, "cat-file", "-s", obj)
	if err != nil {
		return nil, false
	}
	size, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	if err != nil || size > maxScanBytes {
		return nil, false
	}
	data, err := git(ctx, d, top, "cat-file", "blob", obj)
	if err != nil || isBinary(data) {
		return nil, false
	}
	return data, true
}

// relToDir turns a repo-relative path into one relative to the checked
// directory (prefix is that directory relative to the repo top), so every
// Finding.File in a report has the same base. Purely lexical.
func relToDir(prefix, p string) string {
	rel, err := filepath.Rel(filepath.Join("/", prefix), filepath.Join("/", p))
	if err != nil {
		return p
	}
	return rel
}
