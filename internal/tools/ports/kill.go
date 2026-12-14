package ports

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"syscall"
	"time"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/procfs"
)

// Killer sends signals. The real one calls kill(2); tests use a fake that only
// records, so no test can ever signal a real process.
type Killer interface {
	Signal(pid int, sig syscall.Signal) error
}

// SystemKiller signals real processes.
type SystemKiller struct{}

// Signal implements Killer.
func (SystemKiller) Signal(pid int, sig syscall.Signal) error {
	err := syscall.Kill(pid, sig)
	switch {
	case errors.Is(err, syscall.EPERM):
		return apperr.Wrap(apperr.CodePermissionDenied, err, "not allowed to signal pid %d", pid)
	case errors.Is(err, syscall.ESRCH):
		return nil // already gone: the goal is reached
	}
	return err
}

// KillDeps extends Deps with a Killer.
type KillDeps struct {
	Deps
	Killer Killer
	// WaitTimeout is how long to wait for the process to exit after the
	// signal before reporting it as still running.
	WaitTimeout time.Duration
}

// KillOptions configure PlanKill.
type KillOptions struct {
	Port    int
	Force   bool // SIGKILL instead of SIGTERM
	SelfPID int  // tw's own pid: never signalled
}

// PlanKill builds a confirm plan to signal every process listening on a port,
// plus the executor that carries it out. Processes that must not be touched
// (init, kernel threads, tw itself, docker-published ports, unknown owners)
// appear in the plan as blocked actions with the reason.
func PlanKill(ctx context.Context, d KillDeps, o KillOptions) (confirm.Plan, confirm.Executor, error) {
	res, _, err := List(ctx, d.Deps, Options{Port: o.Port})
	if err != nil {
		return confirm.Plan{}, nil, err
	}
	if len(res.Sockets) == 0 {
		return confirm.Plan{}, nil, apperr.New(apperr.CodeNotFound, "nothing is listening on port %d", o.Port)
	}

	_, sigName := SignalFor(o.Force)

	plan := confirm.Plan{Tool: "ports", Summary: fmt.Sprintf("stop what listens on port %d (%s)", o.Port, sigName)}
	startTimes := map[int]uint64{} // pid -> start time when the plan was made
	ancestors := Ancestors(d.FS, o.SelfPID)
	seen := map[string]bool{}

	for _, s := range res.Sockets {
		where := s.Proto + "/" + strconv.Itoa(s.Port)
		act := confirm.Action{Kind: confirm.KindKill}
		switch {
		case s.Container != "":
			act.ID = confirm.ID("ports", "kill", "container", s.Container, where)
			act.Target = "container " + s.Container
			act.Description = fmt.Sprintf("Port %s is published by container %s", where, s.Container)
			act.Blocked = "use: docker stop " + s.Container
		case s.PID == 0:
			act.ID = confirm.ID("ports", "kill", "unknown", where)
			act.Target = "unknown process"
			act.Description = fmt.Sprintf("Owner of %s (user %s)", where, s.User)
			act.Blocked = "owner not visible: run with sudo"
		default:
			act.ID = confirm.ID("ports", "kill", "pid-"+strconv.Itoa(s.PID))
			act.Target = "pid " + strconv.Itoa(s.PID)
			act.Description = fmt.Sprintf("Send %s to %s (pid %d) on %s", sigName, s.Process, s.PID, where)
			p, err := readProcess(d.FS, s.PID)
			refusal := Refusal(s.PID, p.PPID, o.SelfPID, ancestors)
			switch {
			case refusal != "":
				act.Blocked = refusal
			case err != nil:
				act.Blocked = "process already exited"
			default:
				startTimes[s.PID] = p.StartTime
			}
		}
		if seen[act.ID] {
			continue // e.g. one process listening on both tcp and tcp6
		}
		seen[act.ID] = true
		plan.Actions = append(plan.Actions, act)
	}

	exec := func(ctx context.Context, act confirm.Action) error {
		pid, err := strconv.Atoi(act.Target[len("pid "):])
		if err != nil {
			return fmt.Errorf("bad target %q", act.Target)
		}
		// PID reuse guard: if the process exited and the PID was given to a
		// new process between planning and confirming, don't signal it.
		p, err := readProcess(d.FS, pid)
		if err != nil {
			return nil // already gone
		}
		if p.StartTime != startTimes[pid] {
			return fmt.Errorf("pid %d now belongs to a different process; nothing sent", pid)
		}
		return SignalAndWait(ctx, d.FS, d.Killer, d.WaitTimeout, pid, startTimes[pid], o.Force)
	}
	return plan, exec, nil
}

// SignalFor returns the signal to send: SIGTERM asks a process to exit
// cleanly; SIGKILL (force) cannot be caught or ignored.
func SignalFor(force bool) (syscall.Signal, string) {
	if force {
		return syscall.SIGKILL, "SIGKILL"
	}
	return syscall.SIGTERM, "SIGTERM"
}

// Refusal returns why tw must never signal the process pid (whose parent
// is ppid), or "" when it may. self is tw's own PID and ancestors are the
// processes that started it (see Ancestors): signalling those would kill
// the user's shell, or sudo and the shell behind it. `ports kill` and
// `proc kill` both use it, so they refuse exactly the same processes.
func Refusal(pid, ppid, self int, ancestors []int) string {
	switch {
	case pid == 1:
		return "refusing to signal PID 1 (init)"
	case pid == self:
		return "refusing to signal tw itself"
	case slices.Contains(ancestors, pid):
		return "refusing to signal a parent of tw (the shell or program that started it)"
	case Process{PID: pid, PPID: ppid}.isKernelThread():
		return "refusing to signal a kernel thread"
	}
	return ""
}

// maxAncestors bounds the walk up the parent chain, in case /proc is odd.
const maxAncestors = 64

// Ancestors returns the parent, grandparent, ... of pid, up to but not
// including PID 1 (which Refusal always refuses anyway). It stops early
// where a parent can't be read. pid 0 means unknown: no ancestors.
func Ancestors(fsys platform.FS, pid int) []int {
	var out []int
	for range maxAncestors {
		if pid <= 1 {
			break
		}
		p, err := procfs.ReadStat(fsys, pid)
		if err != nil || p.PPID <= 1 || slices.Contains(out, p.PPID) {
			break
		}
		out = append(out, p.PPID)
		pid = p.PPID
	}
	return out
}

// SignalAndWait sends SIGTERM (SIGKILL with force) to pid, then waits up to
// timeout for it to exit. start is the process's start time when the plan
// was made; the caller checks it just before calling, and the wait uses it
// to notice that the PID was reused by a new process (which means ours is
// gone). A process still running after the wait is reported as an error.
func SignalAndWait(ctx context.Context, fsys platform.FS, k Killer, timeout time.Duration, pid int, start uint64, force bool) error {
	sig, _ := SignalFor(force)
	if err := k.Signal(pid, sig); err != nil {
		return err
	}
	if !waitExit(ctx, fsys, timeout, pid, start) {
		if force {
			return fmt.Errorf("still running after SIGKILL (zombie or uninterruptible)")
		}
		return fmt.Errorf("still running after SIGTERM; retry with --force to send SIGKILL")
	}
	return nil
}

// waitExit polls until the process is gone (or its PID was reused).
func waitExit(ctx context.Context, fsys platform.FS, timeout time.Duration, pid int, start uint64) bool {
	deadline := time.Now().Add(timeout)
	for {
		p, err := readProcess(fsys, pid)
		if err != nil || p.StartTime != start || isZombie(fsys, pid) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// isZombie reports whether the process has exited but not been reaped by
// its parent (state Z): it no longer holds the port.
func isZombie(fsys platform.FS, pid int) bool {
	b, err := fsys.ReadFile(path.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return false
	}
	s := string(b)
	if i := lastParen(s); i > 0 && i+2 < len(s) {
		return s[i+2] == 'Z'
	}
	return false
}

func lastParen(s string) int {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == ')' {
			return i
		}
	}
	return -1
}
