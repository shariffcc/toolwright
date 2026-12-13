// Package systemd wraps the systemctl, journalctl and systemd-analyze
// commands that service, boot, logs, cron and snapshot share.
//
// It is tolerant of machines without systemd (containers, WSL): every call
// first checks that systemd is running as PID 1 and otherwise returns
// ErrUnavailable, which tools turn into a warning (PLAN.md §4 "Missing system
// pieces"). The parsers are separate functions so they can be tested against
// real output captured in testdata/fixtures/systemd.
package systemd

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/shariffcc/toolwright/internal/platform"
)

// ErrUnavailable means systemd is not the init system here, so there are no
// units, timers or journal to ask about.
var ErrUnavailable = errors.New("systemd is not running on this system (no /run/systemd/system)")

// ErrNotFound means the named unit does not exist.
var ErrNotFound = errors.New("unit not found")

// DefaultTimeout bounds every command, so a stuck D-Bus can never hang tw.
const DefaultTimeout = 10 * time.Second

// bootedMarker is the directory systemd creates at boot. Its presence is the
// standard test for "systemd is PID 1" (sd_booted(3)). The systemctl binary
// alone proves nothing: plain containers ship it without running it.
const bootedMarker = "/run/systemd/system"

// Booted reports whether systemd is running as the init system.
func Booted(fsys platform.FS) bool {
	fi, err := fsys.Stat(bootedMarker)
	return err == nil && fi.IsDir()
}

// Scope selects the system manager or a user's manager.
type Scope struct {
	// User asks the user manager (systemctl --user).
	User bool
	// Machine is "<user>@.host" to reach another user's manager. Under sudo
	// a plain --user fails ("Failed to connect to bus"), so the CLI sets
	// this to SUDO_USER's manager.
	Machine string
}

// Client runs systemd commands. The zero Timeout means DefaultTimeout.
type Client struct {
	Runner  platform.Runner
	FS      platform.FS
	Scope   Scope
	Timeout time.Duration
}

// commandEnv makes output parseable whatever the user's locale and settings:
// C locale (English messages, plain number formats), no colors, no pager.
var commandEnv = []string{"LC_ALL=C", "SYSTEMD_COLORS=0", "SYSTEMD_PAGER=", "SYSTEMD_LESS="}

// Available returns nil when systemd is running and name is installed.
func (c Client) Available(name string) error {
	if !Booted(c.FS) {
		return ErrUnavailable
	}
	if _, err := c.Runner.LookPath(name); err != nil {
		return fmt.Errorf("%w (%s is not installed)", ErrUnavailable, name)
	}
	return nil
}

// scopeArgs returns the --user/--machine flags for the client's scope.
func (c Client) scopeArgs() []string {
	var args []string
	if c.Scope.User {
		args = append(args, "--user")
	}
	if c.Scope.Machine != "" {
		args = append(args, "--machine="+c.Scope.Machine)
	}
	return args
}

// run checks availability, then runs name with args under a timeout.
func (c Client) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if err := c.Available(name); err != nil {
		return nil, err
	}
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	// context.WithTimeout returns a child context that is cancelled after
	// timeout (or when the parent is). The Runner kills the command then.
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, err := c.Runner.Output(ctx, platform.Cmd{Name: name, Args: args, Env: commandEnv})
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return out, fmt.Errorf("%s did not answer within %s", name, timeout)
		}
		return out, err
	}
	return out, nil
}

// systemctl runs systemctl with the scope flags and --no-pager.
func (c Client) systemctl(ctx context.Context, args ...string) ([]byte, error) {
	// Our flags go first: a caller's args may end with "-- <unit>", after
	// which everything is a unit name.
	full := append(c.scopeArgs(), "--no-pager")
	return c.run(ctx, "systemctl", append(full, args...)...)
}

// IsUnavailable reports whether err means "skip this part with a warning".
func IsUnavailable(err error) bool { return errors.Is(err, ErrUnavailable) }

// trimLines splits output into non-empty, right-trimmed lines.
func trimLines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimRight(l, " \t\r"); l != "" {
			out = append(out, l)
		}
	}
	return out
}
