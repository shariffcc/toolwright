package ports

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strconv"
	"syscall"
	"time"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/confirm"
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
		return confirm.Plan{}, nil, apperr.New(apperr.CodeInternal, "nothing is listening on port %d", o.Port)
	}

	sig, sigName := syscall.SIGTERM, "SIGTERM"
	if o.Force {
		sig, sigName = syscall.SIGKILL, "SIGKILL"
	}

	plan := confirm.Plan{Tool: "ports", Summary: fmt.Sprintf("stop what listens on port %d (%s)", o.Port, sigName)}
	startTimes := map[int]uint64{} // pid -> start time when the plan was made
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
			switch {
			case s.PID == 1:
				act.Blocked = "refusing to signal PID 1 (init)"
			case s.PID == o.SelfPID:
				act.Blocked = "refusing to signal tw itself"
			case err == nil && p.isKernelThread():
				act.Blocked = "refusing to signal a kernel thread"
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
		if err := d.Killer.Signal(pid, sig); err != nil {
			return err
		}
		if !waitExit(ctx, d, pid, startTimes[pid]) {
			if o.Force {
				return fmt.Errorf("still running after SIGKILL (zombie or uninterruptible)")
			}
			return fmt.Errorf("still running after SIGTERM; retry with --force to send SIGKILL")
		}
		return nil
	}
	return plan, exec, nil
}

// waitExit polls until the process is gone (or its PID was reused).
func waitExit(ctx context.Context, d KillDeps, pid int, start uint64) bool {
	deadline := time.Now().Add(d.WaitTimeout)
	for {
		p, err := readProcess(d.FS, pid)
		if err != nil || p.StartTime != start || isZombie(d, pid) {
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
func isZombie(d KillDeps, pid int) bool {
	b, err := d.FS.ReadFile(path.Join("/proc", strconv.Itoa(pid), "stat"))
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
