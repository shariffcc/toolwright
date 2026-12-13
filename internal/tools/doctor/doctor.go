// Package doctor checks that the environment has what Toolwright's commands
// need (git, docker access, sudo, optional tools) and suggests fixes.
// It only inspects; it never changes anything.
package doctor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/dockerx"
	"github.com/shariffcc/toolwright/internal/platform"
)

// Status of a single check.
type Status string

// Check statuses. Only StatusFail makes `tw doctor` exit with code 3.
const (
	StatusOK   Status = "ok"
	StatusInfo Status = "info" // neutral fact, e.g. "running as root"
	StatusWarn Status = "warn" // a feature won't work, tw still runs
	StatusFail Status = "fail" // tw itself is misconfigured
)

// Check is one line of the doctor report.
type Check struct {
	Name   string `json:"name"`
	Status Status `json:"status"`
	Detail string `json:"detail"`
	Fix    string `json:"fix,omitempty"` // a command or hint; never run by tw
}

// Report is the result of Run.
type Report struct {
	Checks []Check        `json:"checks"`
	Counts map[Status]int `json:"counts"`
}

// Failed reports whether any check failed.
func (r Report) Failed() bool { return r.Counts[StatusFail] > 0 }

// DockerVersioner is the part of the docker client doctor needs. Declaring a
// tiny interface where it is *used* (not where it is implemented) is idiomatic
// Go: tests can pass a fake without a real daemon.
type DockerVersioner interface {
	Version(ctx context.Context) (dockerx.Version, error)
	Socket() string
}

// Deps are everything doctor inspects.
type Deps struct {
	FS         platform.FS
	Runner     platform.Runner
	Docker     DockerVersioner
	Identity   platform.Identity
	Groups     func() ([]string, error) // group names of the effective user
	ConfigPath string
	ConfigErr  error  // result of loading the config
	StateDir   string // where the audit log lives
}

// optionalTool is an external program some command uses.
type optionalTool struct {
	name, usedBy, install string
}

var optionalTools = []optionalTool{
	{"git", "tw repos, tw env", "sudo apt install git"},
	{"apt-get", "tw clean (apt cache, autoremove), tw updates", ""},
	{"journalctl", "tw clean (journal vacuum), tw service (log lines)", ""},
	{"systemctl", "tw service, tw cron (timers)", ""},
	{"crontab", "tw cron (your crontab)", ""},
	{"snap", "tw disk / tw clean (old snap revisions)", ""},
	{"systemd-analyze", "tw boot", ""},
}

// Run performs all checks.
func Run(ctx context.Context, d Deps) Report {
	var checks []Check
	checks = append(checks, checkOS(d))
	checks = append(checks, checkConfig(d))
	checks = append(checks, checkStateDir(d))
	checks = append(checks, checkPrivileges(d))
	checks = append(checks, checkDocker(ctx, d))
	for _, t := range optionalTools {
		checks = append(checks, checkTool(d, t))
	}

	r := Report{Checks: checks, Counts: map[Status]int{}}
	for _, c := range checks {
		r.Counts[c.Status]++
	}
	return r
}

func checkOS(d Deps) Check {
	c := Check{Name: "operating system"}
	rel, err := platform.ReadOSRelease(d.FS)
	if err != nil {
		c.Status, c.Detail = StatusWarn, "cannot read /etc/os-release"
		return c
	}
	c.Detail = rel.PrettyName
	ok, why := rel.Supported()
	switch {
	case !ok:
		c.Status, c.Fix = StatusWarn, why
	case why != "":
		c.Status, c.Detail = StatusInfo, rel.PrettyName+" ("+why+")"
	default:
		c.Status = StatusOK
	}
	return c
}

func checkConfig(d Deps) Check {
	c := Check{Name: "config file", Detail: d.ConfigPath}
	switch {
	case d.ConfigErr != nil:
		c.Status, c.Detail, c.Fix = StatusFail, d.ConfigErr.Error(), "tw config edit"
	default:
		if _, err := d.FS.Stat(d.ConfigPath); err != nil {
			c.Status, c.Detail, c.Fix = StatusInfo, "not created, using defaults", "tw config init"
		} else {
			c.Status = StatusOK
		}
	}
	return c
}

// checkStateDir verifies the audit log location is writable (or creatable).
func checkStateDir(d Deps) Check {
	c := Check{Name: "audit log directory", Detail: d.StateDir}
	dir := d.StateDir
	// Walk up to the first existing directory: that is where creation starts.
	for {
		info, err := d.FS.Stat(dir)
		if err == nil {
			if !info.IsDir() {
				c.Status, c.Fix = StatusFail, dir+" exists but is not a directory"
				return c
			}
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	if err := writable(dir); err != nil {
		c.Status, c.Fix = StatusFail, fmt.Sprintf("make %s writable by you", dir)
		return c
	}
	c.Status = StatusOK
	return c
}

// writable probes a directory by creating and removing a temp file.
// It is a package variable so tests can replace it.
var writable = func(dir string) error {
	f, err := os.CreateTemp(dir, ".tw-doctor-*")
	if err != nil {
		return err
	}
	name := f.Name()
	_ = f.Close()
	return os.Remove(name)
}

func checkPrivileges(d Deps) Check {
	c := Check{Name: "privileges"}
	if d.Identity.IsRoot {
		c.Status = StatusInfo
		c.Detail = "running as root"
		if d.Identity.SudoUser != "" {
			c.Detail += " via sudo (user paths resolve to " + d.Identity.Home + ")"
		}
		return c
	}
	if _, err := d.Runner.LookPath("sudo"); err != nil {
		c.Status, c.Detail = StatusWarn, "sudo not installed: system cleanup items will be unavailable"
		c.Fix = "install sudo as root: apt install sudo"
		return c
	}
	groups, err := d.Groups()
	if err == nil && (slices.Contains(groups, "sudo") || slices.Contains(groups, "admin") || slices.Contains(groups, "wheel")) {
		c.Status, c.Detail = StatusOK, "user can use sudo (needed only for system items in tw clean)"
		return c
	}
	c.Status, c.Detail = StatusInfo, "user is not in the sudo group; system cleanup items need an admin"
	return c
}

func checkDocker(ctx context.Context, d Deps) Check {
	c := Check{Name: "docker"}
	if d.Docker == nil {
		c.Status, c.Detail = StatusInfo, "not checked"
		return c
	}
	v, err := d.Docker.Version(ctx)
	switch {
	case err == nil:
		c.Status, c.Detail = StatusOK, fmt.Sprintf("Docker %s (API %s) at %s", v.Version, v.APIVersion, d.Docker.Socket())
	case errors.Is(err, dockerx.ErrUnavailable):
		c.Status, c.Detail = StatusInfo, "not installed or not running: docker items are skipped"
	case apperr.CodeOf(err) == apperr.CodePermissionDenied:
		c.Status, c.Detail = StatusWarn, "socket exists but you have no access: docker items are skipped"
		c.Fix = "sudo usermod -aG docker " + d.Identity.Username + "  (then log out and back in)"
	default:
		c.Status, c.Detail = StatusWarn, err.Error()
	}
	return c
}

func checkTool(d Deps, t optionalTool) Check {
	c := Check{Name: t.name}
	path, err := d.Runner.LookPath(t.name)
	if err != nil {
		c.Status, c.Detail, c.Fix = StatusWarn, "not found (used by "+t.usedBy+")", t.install
		if c.Fix == "" {
			c.Status = StatusInfo
		}
		return c
	}
	c.Status, c.Detail = StatusOK, path
	return c
}
