package proc

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/procfs"
	"github.com/shariffcc/toolwright/internal/tools/ports"
)

// DefaultWaitTimeout is how long `proc kill` waits for a signalled process
// to exit before reporting it as still running.
const DefaultWaitTimeout = 3 * time.Second

// KillDeps is what PlanKill needs from the system; tests pass a fake /proc
// and a Killer that only records.
type KillDeps struct {
	FS platform.FS
	// Killer sends the signal. It is the same interface `ports kill` uses;
	// ports.SystemKiller is the real one.
	Killer      ports.Killer
	LookupUser  func(uid int) string // nil: show the number
	WaitTimeout time.Duration        // 0 means DefaultWaitTimeout
}

// KillOptions configure PlanKill.
type KillOptions struct {
	// Target is a PID, or a name that must equal the process name (comm) or
	// the executable's base name exactly. Fuzzy matching is only for listing.
	Target string
	Force  bool // SIGKILL instead of SIGTERM
	Self   int  // tw's own PID: never signalled, nor are its parents
}

// killTarget is what the plan recorded about one process, so the executor
// can check that the PID still belongs to the same program before signalling.
type killTarget struct {
	pid   int
	start uint64 // start time in ticks since boot
	exe   string // /proc/<pid>/exe link, "" when it could not be read
}

// PlanKill builds a confirm plan with one action per matching process, plus
// the executor that signals them. Processes tw must never signal (PID 1,
// kernel threads, tw itself and the processes that started it) and zombies
// are in the plan as blocked actions.
func PlanKill(ctx context.Context, d KillDeps, o KillOptions) (confirm.Plan, confirm.Executor, error) {
	if d.WaitTimeout <= 0 {
		d.WaitTimeout = DefaultWaitTimeout
	}
	matches, err := findTargets(d.FS, o.Target)
	if err != nil {
		return confirm.Plan{}, nil, err
	}

	_, sigName := ports.SignalFor(o.Force)
	what := strings.TrimSpace(o.Target)
	if isPID(what) {
		what = "pid " + what
	}
	plan := confirm.Plan{Tool: "proc", Summary: fmt.Sprintf("stop %s (%s)", what, sigName), Actions: []confirm.Action{}}
	targets := map[string]killTarget{} // action ID -> what the plan saw
	ancestors := ports.Ancestors(d.FS, o.Self)
	for _, m := range matches {
		p := m.proc
		act := confirm.Action{
			ID:          confirm.ID("proc", "kill", "pid-"+strconv.Itoa(p.PID)),
			Kind:        confirm.KindKill,
			Target:      "pid " + strconv.Itoa(p.PID),
			Description: fmt.Sprintf("Send %s to %s (pid %d, user %s)", sigName, p.Name, p.PID, userName(Deps{LookupUser: d.LookupUser}, p.UID)),
		}
		refusal := ports.Refusal(p.PID, p.PPID, o.Self, ancestors)
		switch {
		case refusal != "":
			act.Blocked = refusal
		case p.State == 'Z':
			act.Blocked = "already exited (zombie): its parent has not reaped it yet"
		default:
			targets[act.ID] = killTarget{pid: p.PID, start: p.StartTicks, exe: m.exe}
		}
		plan.Actions = append(plan.Actions, act)
	}

	exec := func(ctx context.Context, act confirm.Action) error {
		want, ok := targets[act.ID]
		if !ok {
			return fmt.Errorf("unknown action %q", act.ID)
		}
		// PID reuse guard: if the process exited and its PID was given to a
		// new process, or it exec'd another program, between planning and
		// confirming, don't signal it.
		now, err := procfs.ReadStat(d.FS, want.pid)
		switch {
		case errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH):
			return nil // already gone: the goal is reached
		case err != nil:
			return fmt.Errorf("pid %d: %w; nothing sent", want.pid, err)
		}
		if now.StartTicks != want.start || readExe(d.FS, want.pid) != want.exe {
			return fmt.Errorf("pid %d now belongs to a different process; nothing sent", want.pid)
		}
		return ports.SignalAndWait(ctx, d.FS, d.Killer, d.WaitTimeout, want.pid, want.start, o.Force)
	}
	return plan, exec, nil
}

// match is one process selected by findTargets.
type match struct {
	proc procfs.Proc
	exe  string
}

// findTargets resolves a PID or an exact name to processes, sorted by PID.
func findTargets(fsys platform.FS, target string) ([]match, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return nil, apperr.Usage("give a PID or a process name")
	}
	if isPID(target) {
		pid, err := strconv.Atoi(target)
		if err != nil || pid < 1 {
			return nil, apperr.Usage("invalid PID %q", target)
		}
		p, err := procfs.Read(fsys, pid)
		if err != nil {
			return nil, apperr.New(apperr.CodeNotFound, "no process with PID %d", pid)
		}
		return []match{{proc: p, exe: readExe(fsys, pid)}}, nil
	}
	if strings.Contains(target, "/") {
		return nil, apperr.Usage("give a process name or PID, not a path (%q)", target)
	}

	pids, err := procfs.PIDs(fsys)
	if err != nil {
		return nil, fmt.Errorf("listing processes: %w", err)
	}
	slices.Sort(pids)
	var out []match
	for _, pid := range pids {
		p, err := procfs.Read(fsys, pid)
		if err != nil {
			continue // exited while we looked
		}
		exe := readExe(fsys, pid)
		if p.Name == target || exeBase(exe) == target {
			out = append(out, match{proc: p, exe: exe})
		}
	}
	if len(out) == 0 {
		return nil, apperr.New(apperr.CodeNotFound, "no process named %q (the name must match exactly; see `tw proc %s`)", target, target)
	}
	return out, nil
}

// isPID reports whether s is all digits. strconv.Atoi alone would also
// accept "+12" or "-1".
func isPID(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

// readExe reads the /proc/<pid>/exe link. It fails for other users'
// processes (unless root) and for kernel threads; "" then stands for
// "unreadable", which the executor compares like any other value.
func readExe(fsys platform.FS, pid int) string {
	exe, err := fsys.Readlink(path.Join("/proc", strconv.Itoa(pid), "exe"))
	if err != nil {
		return ""
	}
	return exe
}

// exeBase is the base name of an exe link. When the binary was replaced or
// deleted after the process started, the kernel appends " (deleted)".
func exeBase(exe string) string {
	if exe == "" {
		return ""
	}
	return path.Base(strings.TrimSuffix(exe, " (deleted)"))
}
