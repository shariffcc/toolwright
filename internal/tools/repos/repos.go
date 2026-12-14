// Package repos finds git repositories under the project roots and reports
// what needs attention in each: uncommitted changes, unpushed commits,
// commits to pull, stashes. It also plans `git pull --ff-only` for the clean
// ones. Scanning is read-only and offline unless Options.Fetch is set.
package repos

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/shariffcc/toolwright/internal/platform"
)

// Reasons a repository needs attention (Repo.Reasons).
const (
	ReasonDirty        = "dirty"         // uncommitted or untracked files
	ReasonBehind       = "behind"        // upstream has commits to pull
	ReasonUnpushed     = "unpushed"      // local commits not on any remote
	ReasonStash        = "stash"         // stash entries
	ReasonNoUpstream   = "no upstream"   // branch does not track a remote branch
	ReasonUpstreamGone = "upstream gone" // tracked remote branch was deleted
	ReasonDetached     = "detached"      // HEAD is not on a branch
	ReasonFetchFailed  = "fetch failed"  // only with Options.Fetch
	ReasonError        = "error"         // git failed; see Repo.Error
)

// Repo is the state of one repository.
type Repo struct {
	Path     string `json:"path"`
	Name     string `json:"name"`             // base name of Path
	Branch   string `json:"branch,omitempty"` // "" when detached
	Detached bool   `json:"detached"`
	Head     string `json:"head,omitempty"` // commit hash, "" when there are no commits
	Upstream string `json:"upstream,omitempty"`
	// UpstreamGone means a tracking branch is configured but the remote
	// branch no longer exists.
	UpstreamGone bool `json:"upstream_gone,omitempty"`
	// Dirty counts every file `git status` lists, untracked included.
	// Untracked is the part of Dirty that is untracked.
	Dirty     int `json:"dirty"`
	Untracked int `json:"untracked"`
	// Ahead and Behind compare with the upstream as last fetched; without
	// --fetch they can be stale.
	Ahead  int `json:"ahead"`
	Behind int `json:"behind"`
	// Unpushed is Ahead when there is an upstream, otherwise the number of
	// commits on HEAD that no remote-tracking branch contains.
	Unpushed int `json:"unpushed"`
	Stashes  int `json:"stashes"`
	// LastCommit is the committer date of HEAD; nil for a repo with no
	// commits. Formatting the age ("3d ago") is left to the CLI.
	LastCommit     *time.Time `json:"last_commit,omitempty"`
	NeedsAttention bool       `json:"needs_attention"`
	Reasons        []string   `json:"reasons"`
	FetchError     string     `json:"fetch_error,omitempty"`
	Error          string     `json:"error,omitempty"`
}

// Counts summarise a scan. They cover every repository found, even when
// Options.Dirty hides the clean ones from Report.Repos.
type Counts struct {
	Total          int `json:"total"`
	Dirty          int `json:"dirty"`
	NeedsAttention int `json:"needs_attention"`
	Errors         int `json:"errors"`
}

// Report is the result of Scan.
type Report struct {
	Repos    []Repo   `json:"repos"`
	Warnings []string `json:"warnings"`
	Counts   Counts   `json:"counts"`
}

// Deps are what Scan needs from the system.
type Deps struct {
	FS     platform.FS
	Runner platform.Runner
}

// Options configure Scan.
type Options struct {
	Roots    []string // absolute directories to search
	MaxDepth int      // 0 = DefaultMaxDepth
	Dirty    bool     // only return repos that need attention
	// Fetch runs `git fetch` in each repo first, so ahead/behind reflect
	// the remote now rather than at the last fetch. Off by default: a scan
	// should be fast and work offline.
	Fetch        bool
	Concurrency  int           // parallel inspections; 0 = 8
	FetchTimeout time.Duration // per-repo limit for git fetch; 0 = 60s
}

const (
	defaultConcurrency  = 8
	fetchConcurrency    = 4 // be gentle with remotes and the network
	defaultFetchTimeout = 60 * time.Second
)

// gitEnv is added to every git call.
var gitEnv = []string{
	"GIT_TERMINAL_PROMPT=0", // never ask for a username/password; fail instead
	"GIT_OPTIONAL_LOCKS=0",  // status must not take the index lock (another git may be running)
	"LC_ALL=C",              // stable, English messages for errors we show
}

// netEnv is added to git calls that reach a remote (fetch, pull), on top of
// gitEnv: no askpass program either (an empty GIT_ASKPASS overrides
// core.askPass and SSH_ASKPASS for git; SSH_ASKPASS_REQUIRE=never for
// ssh), so a missing credential fails instead of opening a dialog.
var netEnv = append(append([]string{}, gitEnv...), "GIT_ASKPASS=", "SSH_ASKPASS_REQUIRE=never")

// netGit builds a git command that talks to a remote. It runs detached from
// the terminal (setsid, stdin /dev/null), so ssh can never stop to ask for
// a passphrase or host key and hang the scan.
func netGit(path string, args ...string) platform.Cmd {
	c := git(path, args...)
	c.Env = netEnv
	c.Detach = true
	return c
}

// noFSMonitor turns off core.fsmonitor for every call: a repo's own
// .git/config can name a program there, and git would run it on status.
// Filters (filter.*.clean) still apply, exactly as when the user runs git.
var noFSMonitor = []string{"-c", "core.fsmonitor=false"}

// gitLocationEnv are variables that tell git which repository to use. A
// git hook (or `git rebase --exec`, `git bisect run`) exports them for its
// own repository; inherited, they would make every git call tw runs use
// that one repository, whatever -C says. They are removed, not overridden.
var gitLocationEnv = []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE"}

// git builds a git command run against the repo at path.
func git(path string, args ...string) platform.Cmd {
	full := append(append([]string{}, noFSMonitor...), "-C", path)
	return platform.Cmd{Name: "git", Args: append(full, args...), Env: gitEnv, Unset: gitLocationEnv}
}

// Scan finds repositories under opts.Roots and inspects each one. Problems
// with a single repository are recorded in that Repo, never returned as an
// error; the error is only non-nil when ctx is cancelled.
func Scan(ctx context.Context, d Deps, opts Options) (Report, error) {
	paths, warnings, err := Find(ctx, d.FS, opts.Roots, opts.MaxDepth)
	if err != nil {
		return Report{}, err
	}

	fetchErrs := make([]error, len(paths))
	if opts.Fetch {
		fetchErrs = fetchAll(ctx, d.Runner, paths, opts.FetchTimeout)
	}

	limit := opts.Concurrency
	if limit <= 0 {
		limit = defaultConcurrency
	}
	// Each goroutine writes only its own slot, so no mutex is needed, and
	// the result keeps Find's sorted order.
	repos := make([]Repo, len(paths))
	var g errgroup.Group
	g.SetLimit(limit)
	for i, p := range paths {
		g.Go(func() error {
			repos[i] = Inspect(ctx, d.Runner, p)
			if fetchErrs[i] != nil {
				repos[i].FetchError = fetchErrs[i].Error()
				repos[i].Reasons = append(repos[i].Reasons, ReasonFetchFailed)
				repos[i].NeedsAttention = true
			}
			return nil // per-repo problems live in the Repo, not here
		})
	}
	_ = g.Wait() // always nil: the goroutines never return an error
	if err := ctx.Err(); err != nil {
		return Report{}, err
	}

	r := Report{Repos: []Repo{}, Warnings: warnings}
	if r.Warnings == nil {
		r.Warnings = []string{} // JSON [] instead of null
	}
	for _, repo := range repos {
		r.Counts.Total++
		if repo.Dirty > 0 {
			r.Counts.Dirty++
		}
		if repo.NeedsAttention {
			r.Counts.NeedsAttention++
		}
		if repo.Error != "" {
			r.Counts.Errors++
		}
		if repo.FetchError != "" {
			r.Warnings = append(r.Warnings, fmt.Sprintf("fetch failed in %s: %s", repo.Path, repo.FetchError))
		}
		if opts.Dirty && !repo.NeedsAttention {
			continue
		}
		r.Repos = append(r.Repos, repo)
	}
	return r, nil
}

// fetchAll runs `git fetch` in every repo that has a remote, a few at a
// time. The returned slice has one entry per path (nil = ok or skipped).
func fetchAll(ctx context.Context, run platform.Runner, paths []string, timeout time.Duration) []error {
	if timeout <= 0 {
		timeout = defaultFetchTimeout
	}
	errs := make([]error, len(paths))
	var g errgroup.Group
	g.SetLimit(fetchConcurrency)
	for i, p := range paths {
		g.Go(func() error {
			errs[i] = fetchOne(ctx, run, p, timeout)
			return nil
		})
	}
	_ = g.Wait()
	return errs
}

func fetchOne(ctx context.Context, run platform.Runner, path string, timeout time.Duration) error {
	// A repo without remotes has nothing to fetch; plain `git fetch` would
	// fail with "'origin' does not appear to be a git repository".
	out, err := run.Output(ctx, git(path, "remote"))
	if err != nil {
		return gitErr(err)
	}
	if strings.TrimSpace(string(out)) == "" {
		return nil
	}
	// A per-repo deadline so one unreachable host can't stall the scan.
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// No --all or --prune: fetch exactly what a plain `git fetch` would and
	// never delete remote-tracking refs behind the user's back.
	if _, err := run.Output(ctx, netGit(path, "fetch", "--quiet")); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("timed out after %s", timeout)
		}
		return gitErr(err)
	}
	return nil
}

// Inspect reads the state of one repository with read-only git commands.
// Failures are recorded in Repo.Error; it never panics or aborts.
func Inspect(ctx context.Context, run platform.Runner, path string) Repo {
	r := Repo{Path: path, Name: filepath.Base(path), Reasons: []string{}}

	out, err := run.Output(ctx, git(path, "status", "--porcelain=v2", "--branch"))
	if err != nil {
		return r.fail(err)
	}
	st, err := parseStatus(out)
	if err != nil {
		return r.fail(err)
	}
	r.Branch, r.Detached, r.Head = st.Branch, st.Detached, st.OID
	r.Upstream, r.UpstreamGone = st.Upstream, st.UpstreamGone
	r.Dirty, r.Untracked = st.Changed+st.Untracked, st.Untracked
	r.Ahead, r.Behind = st.Ahead, st.Behind

	if out, err = run.Output(ctx, git(path, "stash", "list")); err != nil {
		return r.fail(err)
	}
	r.Stashes = countLines(out)

	// A repo with no commits yet has no HEAD: `git log` and `rev-list HEAD`
	// would fail, and there is nothing unpushed anyway.
	if st.HasCommits {
		if out, err = run.Output(ctx, git(path, "log", "-1", "--format=%ct")); err != nil {
			return r.fail(err)
		}
		sec, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
		if err != nil {
			return r.fail(fmt.Errorf("unexpected commit time %q", strings.TrimSpace(string(out))))
		}
		t := time.Unix(sec, 0)
		r.LastCommit = &t

		if st.HasAB {
			r.Unpushed = st.Ahead
		} else {
			// No (usable) upstream: count commits that no remote-tracking
			// branch has. With no remotes at all this is every commit.
			out, err = run.Output(ctx, git(path, "rev-list", "--count", "HEAD", "--not", "--remotes"))
			if err != nil {
				return r.fail(err)
			}
			n, err := strconv.Atoi(strings.TrimSpace(string(out)))
			if err != nil {
				return r.fail(fmt.Errorf("unexpected rev-list output %q", strings.TrimSpace(string(out))))
			}
			r.Unpushed = n
		}
	}

	r.Reasons = reasons(r)
	r.NeedsAttention = len(r.Reasons) > 0
	return r
}

// reasons lists why a repo needs attention, in a fixed order.
func reasons(r Repo) []string {
	out := []string{}
	add := func(cond bool, reason string) {
		if cond {
			out = append(out, reason)
		}
	}
	add(r.Dirty > 0, ReasonDirty)
	add(r.Behind > 0, ReasonBehind)
	add(r.Unpushed > 0, ReasonUnpushed)
	add(r.Stashes > 0, ReasonStash)
	add(r.Detached, ReasonDetached)
	add(!r.Detached && r.Upstream == "", ReasonNoUpstream)
	add(r.UpstreamGone, ReasonUpstreamGone)
	return out
}

// fail records err on the repo. Whatever was read before the failure stays.
func (r Repo) fail(err error) Repo {
	r.Error = gitErr(err).Error()
	r.Reasons = []string{ReasonError}
	r.NeedsAttention = true
	return r
}

// gitErr turns a failed git command into a short message: git's own stderr
// (e.g. "fatal: detected dubious ownership...") is far more useful than
// "exit status 128".
func gitErr(err error) error {
	var ce *platform.CmdError
	if errors.As(err, &ce) {
		if msg := gitMessage(ce.Stderr); msg != "" {
			return errors.New(msg)
		}
	}
	return err
}

// gitMessage picks the most useful line of git's stderr: the first
// "fatal:" or "error:" line, else the first line that is not a "hint:".
func gitMessage(stderr string) string {
	first := ""
	for line := range strings.SplitSeq(stderr, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "" || strings.HasPrefix(line, "hint:"):
			continue
		case strings.HasPrefix(line, "fatal:") || strings.HasPrefix(line, "error:"):
			return line
		case first == "":
			first = line
		}
	}
	return first
}
