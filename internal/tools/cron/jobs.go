package cron

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/shariffcc/toolwright/internal/platform"
)

// Kinds of job.
const (
	KindCrontab = "crontab"     // a line of a crontab file
	KindFolder  = "cron_folder" // a script in /etc/cron.{hourly,daily,...}
	KindTimer   = "timer"       // a systemd timer
)

// Where Debian's cron reads crontabs.
const (
	systemCrontab = "/etc/crontab"
	cronD         = "/etc/cron.d"
	spoolDir      = "/var/spool/cron/crontabs"
	anacronPath   = "/usr/sbin/anacron"
)

// Job is one scheduled job.
type Job struct {
	Schedule   string    `json:"schedule"`       // plain English, e.g. "Every Monday at 02:00"
	Expression string    `json:"expression"`     // as written; "" for folder scripts run by anacron
	Next       time.Time `json:"next,omitzero"`  // absent: at boot, by anacron, or not scheduled
	Command    string    `json:"command"`        // what runs (for a timer, the unit it starts)
	User       string    `json:"user,omitempty"` // empty for system timers: the service's User= decides
	Source     string    `json:"source"`         // file:line, a script path, or the timer unit
	Kind       string    `json:"kind"`           // crontab, cron_folder or timer

	// file and line order jobs with the same next run (unexported: not
	// part of the JSON).
	file string
	line int
}

// Report is the result of `tw cron`.
type Report struct {
	Jobs []Job `json:"jobs"` // soonest first; jobs without a next run last
}

// Deps is how the tool reaches the system.
type Deps struct {
	FS     platform.FS
	Runner platform.Runner // runs `crontab -l` when not root
	IsRoot bool            // root reads every user's crontab from the spool
	User   string          // whose crontab `crontab -l` shows

	Timers Timers // system timers; nil skips them
	// UserTimers are the user's own timers; nil skips them. UserTimersOwner
	// names that user for the User column.
	UserTimers      Timers
	UserTimersOwner string

	Now time.Time // in the system's time zone: cron runs on local time

	// RootUID is the owner cron requires for /etc/cron.d files: 0, except
	// in tests, whose temp files belong to the test user.
	RootUID int
}

// List collects every job from every source. Problems with one source are
// warnings; the others are still listed.
func List(ctx context.Context, d Deps) (Report, []string) {
	c := collector{now: d.Now, rootUID: d.RootUID}

	c.systemFile(d.FS, systemCrontab)
	c.cronD(d.FS)
	c.folders(d.FS)
	if d.IsRoot {
		c.spool(d.FS)
	} else {
		c.ownCrontab(ctx, d.Runner, d.User)
		c.warn("other users' crontabs are not listed: they need root (run with sudo)")
	}
	if d.Timers != nil {
		c.timers(ctx, d.Timers, "", "")
	}
	if d.UserTimers != nil {
		c.timers(ctx, d.UserTimers, d.UserTimersOwner, " (user)")
	}

	slices.SortStableFunc(c.jobs, func(a, b Job) int {
		switch {
		case a.Next.IsZero() != b.Next.IsZero():
			if a.Next.IsZero() {
				return 1
			}
			return -1
		case !a.Next.Equal(b.Next):
			return a.Next.Compare(b.Next)
		}
		// Then by file and by line as a number ("f:9" before "f:10").
		if n := strings.Compare(a.file, b.file); n != 0 {
			return n
		}
		return cmp.Compare(a.line, b.line)
	})
	if c.jobs == nil {
		c.jobs = []Job{}
	}
	return Report{Jobs: c.jobs}, c.warnings
}

// collector gathers jobs and warnings from the sources.
type collector struct {
	now      time.Time
	rootUID  int
	jobs     []Job
	warnings []string
	// runParts are the /etc/crontab lines that run a cron.* folder, by
	// folder; the folder's scripts take their schedule.
	runParts map[string]entry
}

func (c *collector) warn(format string, args ...any) {
	c.warnings = append(c.warnings, fmt.Sprintf(format, args...))
}

// add turns a crontab entry into a job.
func (c *collector) add(e entry, file string) {
	c.jobs = append(c.jobs, Job{
		Schedule: e.sched.Describe(), Expression: e.sched.Expr, Next: c.next(e.sched),
		Command: e.command, User: e.user, Source: fmt.Sprintf("%s:%d", file, e.line), Kind: KindCrontab,
		file: file, line: e.line,
	})
}

func (c *collector) next(s Schedule) time.Time {
	t, ok := s.Next(c.now)
	if !ok {
		return time.Time{}
	}
	return t
}

// systemFile reads /etc/crontab: lines with a user field. Lines that run a
// cron.* folder are kept aside for folders().
func (c *collector) systemFile(fsys platform.FS, name string) {
	data, err := fsys.ReadFile(name)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			c.warn("%s: %v", name, err)
		}
		return
	}
	for _, e := range c.parse(name, data, true) {
		if dir := runPartsDir(e.command); dir != "" {
			if c.runParts == nil {
				c.runParts = map[string]entry{}
			}
			c.runParts[dir] = e
			continue
		}
		c.add(e, name)
	}
}

// cronD reads /etc/cron.d. cron skips files whose names break the
// run-parts rule (letters, digits, "_" and "-" only), so a "backup.cron"
// there never runs: worth a warning, except for the packaging leftovers
// that are skipped on purpose.
func (c *collector) cronD(fsys platform.FS) {
	entries, err := fsys.ReadDir(cronD)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			c.warn("%s: %v", cronD, err)
		}
		return
	}
	for _, de := range entries {
		name := path.Join(cronD, de.Name())
		if de.IsDir() {
			continue
		}
		if !ValidRunPartsName(de.Name()) {
			if !quietlySkipped(de.Name()) {
				c.warn("%s is ignored by cron: file names there may only have letters, digits, _ and -", name)
			}
			continue
		}
		if why := c.ignoredByCron(fsys, name); why != "" {
			c.warn("%s is ignored by cron: %s", name, why)
			continue
		}
		data, err := fsys.ReadFile(name)
		if err != nil {
			c.warn("%s: %v", name, err)
			continue
		}
		for _, e := range c.parse(name, data, true) {
			c.add(e, name)
		}
	}
}

// ignoredByCron says why Debian's cron would skip a file in /etc/cron.d
// (database.c: a symlink must be owned by root; the file it reaches must
// be a regular file owned by root, not writable by group or others, with
// one hard link), or "" if cron reads it.
func (c *collector) ignoredByCron(fsys platform.FS, name string) string {
	link, err := fsys.Lstat(name)
	if err != nil {
		return err.Error()
	}
	if link.Mode()&fs.ModeSymlink != 0 && !c.ownedByRoot(link) {
		return "a symlink not owned by root"
	}
	info, err := fsys.Stat(name) // follows a link, like cron
	switch {
	case err != nil:
		return err.Error()
	case !info.Mode().IsRegular():
		return "not a regular file"
	case !c.ownedByRoot(info):
		return "not owned by root"
	case info.Mode().Perm()&0o022 != 0:
		return "writable by group or others"
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Nlink != 1 {
		return "it has more than one hard link"
	}
	return ""
}

// ownedByRoot checks the file's owner; without ownership data (a fake
// filesystem) it assumes root.
func (c *collector) ownedByRoot(info fs.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return !ok || int(st.Uid) == c.rootUID
}

// folders lists the scripts in /etc/cron.{hourly,daily,weekly,monthly}
// with the schedule of the /etc/crontab line that runs them.
func (c *collector) folders(fsys platform.FS) {
	_, err := fsys.Stat(anacronPath)
	anacron := err == nil
	for _, period := range []string{"hourly", "daily", "weekly", "monthly"} {
		dir := "/etc/cron." + period
		entries, err := fsys.ReadDir(dir)
		if err != nil {
			continue // a missing folder has no jobs
		}
		e, scheduled := c.runParts[dir]
		for _, de := range entries {
			if !ValidRunPartsName(de.Name()) {
				continue // run-parts skips these silently, by design
			}
			script := path.Join(dir, de.Name())
			info, err := fsys.Stat(script) // follows links, like run-parts
			if err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
				continue // run-parts only runs executable files
			}
			if !scheduled {
				c.warn("%s is not run: no line in %s runs %s", script, systemCrontab, dir)
				continue
			}
			job := Job{
				Command: script, User: e.user, Source: fmt.Sprintf("%s (%s:%d)", script, systemCrontab, e.line),
				Kind: KindFolder, file: script,
			}
			// Debian's /etc/crontab lines read "test -x /usr/sbin/anacron ||
			// run-parts ...": with anacron installed, cron leaves the
			// folder to anacron, which runs it once a period, whenever the
			// machine is on.
			if anacron && strings.Contains(e.command, anacronPath) {
				job.Schedule = capitalize(period) + ", by anacron"
			} else {
				job.Schedule, job.Expression, job.Next = e.sched.Describe(), e.sched.Expr, c.next(e.sched)
			}
			c.jobs = append(c.jobs, job)
		}
	}
}

// spool reads every user's crontab (root only).
func (c *collector) spool(fsys platform.FS) {
	entries, err := fsys.ReadDir(spoolDir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			c.warn("%s: %v", spoolDir, err)
		}
		return
	}
	for _, de := range entries {
		if !de.Type().IsRegular() {
			continue
		}
		name := path.Join(spoolDir, de.Name())
		data, err := fsys.ReadFile(name)
		if err != nil {
			c.warn("%s: %v", name, err)
			continue
		}
		for _, e := range c.parse(name, data, false) {
			e.user = de.Name() // the file is named after its owner
			c.add(e, name)
		}
	}
}

// ownCrontab reads the user's crontab with `crontab -l`: the spool is not
// readable by users.
func (c *collector) ownCrontab(ctx context.Context, runner platform.Runner, user string) {
	if _, err := runner.LookPath("crontab"); err != nil {
		return // cron is not installed: no crontab to read
	}
	out, err := runner.Output(ctx, platform.Cmd{Name: "crontab", Args: []string{"-l"}})
	if err != nil {
		var ce *platform.CmdError
		if errors.As(err, &ce) && ce.ExitCode == 1 && strings.Contains(ce.Stderr, "no crontab for") {
			return // no crontab: no jobs, not an error
		}
		c.warn("crontab -l: %v", err)
		return
	}
	for _, e := range c.parse("crontab -l", out, false) {
		e.user = user
		c.add(e, "crontab -l")
	}
}

// runPartsDir returns the folder a `run-parts` command runs, or "".
var runPartsRe = regexp.MustCompile(`\brun-parts\b.*?(/etc/cron\.(?:hourly|daily|weekly|monthly))\b`)

func runPartsDir(command string) string {
	if m := runPartsRe.FindStringSubmatch(command); m != nil {
		return m[1]
	}
	return ""
}

var runPartsName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// ValidRunPartsName reports whether run-parts (and cron, for /etc/cron.d)
// accepts a file name: letters, digits, "_" and "-" only, so no dots.
// Checked on Debian 12, Ubuntu 22.04 and 24.04.
func ValidRunPartsName(name string) bool { return runPartsName.MatchString(name) }

// quietlySkipped are names packaging leaves behind; cron skipping them is
// the point, so they get no warning.
func quietlySkipped(name string) bool {
	if strings.HasPrefix(name, ".") || strings.HasSuffix(name, "~") {
		return true
	}
	for _, suffix := range []string{".dpkg-old", ".dpkg-dist", ".dpkg-new", ".dpkg-tmp", ".ucf-old", ".ucf-dist", ".ucf-new"} {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}
