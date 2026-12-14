package proc

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/tools/ports"
)

// recordingKiller records signals instead of sending them, so tests that
// use a fake /proc can never signal a real process.
type recordingKiller struct {
	mu       sync.Mutex
	sent     []string
	err      error         // returned by Signal when set
	onSignal func(pid int) // lets a test simulate the process exiting
}

func (k *recordingKiller) Signal(pid int, sig syscall.Signal) error {
	k.mu.Lock()
	k.sent = append(k.sent, fmt.Sprintf("%d %s", pid, sig))
	k.mu.Unlock()
	if k.err != nil {
		return k.err
	}
	if k.onSignal != nil {
		k.onSignal(pid)
	}
	return nil
}

func (k *recordingKiller) signals() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]string(nil), k.sent...)
}

// kproc writes a process for the kill tests: parent, state, start ticks and
// the exe link ("" for none, as for kernel threads).
func (f *fakeSystem) kproc(pid, ppid int, name string, state byte, start uint64, exe string) {
	f.t.Helper()
	dir := strconv.Itoa(pid)
	f.write(dir+"/stat", fmt.Sprintf("%d (%s) %c %d %d %d 0 -1 0 0 0 0 0 1 0 0 0 20 0 1 0 %d 1000 10", pid, name, state, ppid, pid, pid, start))
	f.write(dir+"/comm", name+"\n")
	f.write(dir+"/status", "Name:\t"+name+"\nUid:\t1000\t1000\t1000\t1000\n")
	link := filepath.Join(f.root, "proc", dir, "exe")
	_ = os.Remove(link)
	if exe != "" {
		// A dangling symlink is fine: only its target text is read.
		require.NoError(f.t, os.Symlink(exe, link))
		f.write(dir+"/cmdline", exe+"\x00")
	}
}

func (f *fakeSystem) exit(pid int) {
	require.NoError(f.t, os.RemoveAll(filepath.Join(f.root, "proc", strconv.Itoa(pid))))
}

func (f *fakeSystem) killDeps(k ports.Killer) KillDeps {
	return KillDeps{
		FS: platform.OSFS{Root: f.root}, Killer: k, WaitTimeout: 300 * time.Millisecond,
		LookupUser: func(int) string { return "you" },
	}
}

// standardKill: init, kthreadd and a kernel worker, tw itself (pid 777),
// three "worker" processes (one found only by its exe name), a zombie
// worker and an unrelated "workerd".
func standardKill(t *testing.T) *fakeSystem {
	f := newFakeSystem(t)
	f.kproc(1, 0, "systemd", 'S', 1, "/usr/lib/systemd/systemd")
	f.kproc(2, 0, "kthreadd", 'S', 2, "")
	f.kproc(50, 2, "kworker/0:1", 'I', 3, "")
	f.kproc(777, 1, "tw", 'S', 4, "/usr/local/bin/tw")
	f.kproc(100, 1, "worker", 'S', 100, "/opt/app/worker")
	f.kproc(101, 1, "worker", 'S', 101, "/opt/app/worker")
	f.kproc(102, 1, "python3", 'S', 102, "/opt/app/bin/worker") // comm differs, exe matches
	f.kproc(103, 1, "worker", 'Z', 103, "")
	f.kproc(200, 1, "workerd", 'S', 200, "/usr/sbin/workerd")
	return f
}

func plannedTargets(plan confirm.Plan) []string {
	var out []string
	for _, a := range plan.Actions {
		out = append(out, a.Target)
	}
	return out
}

func TestKillNameMatchesSeveralProcessesExactly(t *testing.T) {
	f := standardKill(t)
	k := &recordingKiller{}
	plan, _, err := PlanKill(context.Background(), f.killDeps(k), KillOptions{Target: "worker", Self: 777})
	require.NoError(t, err)
	require.NoError(t, plan.Validate())
	assert.Equal(t, "proc", plan.Tool)
	// Not 200 ("workerd"): a name must match exactly, never fuzzily.
	assert.Equal(t, []string{"pid 100", "pid 101", "pid 102", "pid 103"}, plannedTargets(plan))
	assert.Len(t, plan.Runnable(), 3)
	assert.Equal(t, "proc.kill.pid-100", plan.Actions[0].ID)
	assert.Equal(t, confirm.KindKill, plan.Actions[0].Kind)
	assert.Equal(t, "Send SIGTERM to worker (pid 100, user you)", plan.Actions[0].Description)
	assert.Contains(t, plan.Actions[3].Blocked, "zombie")
	assert.Empty(t, k.signals(), "planning never signals")
}

func TestKillRefusesUnsafeTargets(t *testing.T) {
	f := standardKill(t)
	for _, tt := range []struct{ target, blocked string }{
		{"1", "PID 1"},
		{"systemd", "PID 1"},
		{"2", "kernel thread"},
		{"50", "kernel thread"},
		{"777", "tw itself"},
		{"tw", "tw itself"},
	} {
		k := &recordingKiller{}
		plan, run, err := PlanKill(context.Background(), f.killDeps(k), KillOptions{Target: tt.target, Self: 777})
		require.NoError(t, err, tt.target)
		require.Len(t, plan.Actions, 1, tt.target)
		assert.Contains(t, plan.Actions[0].Blocked, tt.blocked, tt.target)

		// Even --yes runs nothing: there is no runnable action.
		decision, chosen, err := confirm.Decide(context.Background(), plan, confirm.Options{Yes: true})
		require.NoError(t, err)
		assert.Equal(t, confirm.NothingToDo, decision, tt.target)
		confirm.Execute(context.Background(), chosen, run, nil)
		assert.Empty(t, k.signals(), tt.target)
	}
}

// `tw proc kill zsh` from a zsh must not kill the shell tw runs in, nor
// (under sudo) sudo or the shell behind it: every process that started tw
// is refused, like tw itself.
func TestKillRefusesTwsParents(t *testing.T) {
	f := newFakeSystem(t)
	f.kproc(1, 0, "systemd", 'S', 1, "/usr/lib/systemd/systemd")
	f.kproc(500, 1, "zsh", 'S', 5, "/usr/bin/zsh")
	f.kproc(600, 500, "sudo", 'S', 6, "/usr/bin/sudo")
	f.kproc(777, 600, "tw", 'S', 7, "/usr/local/bin/tw")
	f.kproc(800, 1, "zsh", 'S', 8, "/usr/bin/zsh") // another terminal's shell

	assert.Equal(t, []int{600, 500}, ports.Ancestors(platform.OSFS{Root: f.root}, 777))

	k := &recordingKiller{}
	plan, _, err := PlanKill(context.Background(), f.killDeps(k), KillOptions{Target: "zsh", Force: true, Self: 777})
	require.NoError(t, err)
	require.Len(t, plan.Actions, 2)
	assert.Equal(t, "pid 500", plan.Actions[0].Target)
	assert.Contains(t, plan.Actions[0].Blocked, "parent of tw")
	assert.Equal(t, "pid 800", plan.Actions[1].Target)
	assert.Empty(t, plan.Actions[1].Blocked, "other shells may be stopped")

	plan, _, err = PlanKill(context.Background(), f.killDeps(k), KillOptions{Target: "sudo", Self: 777})
	require.NoError(t, err)
	assert.Contains(t, plan.Actions[0].Blocked, "parent of tw")
	assert.Empty(t, k.signals())
}

// The real parent of the test binary (go test) is refused too.
func TestKillRefusesRealParent(t *testing.T) {
	k := &recordingKiller{}
	plan, _, err := PlanKill(context.Background(), KillDeps{FS: platform.OSFS{}, Killer: k},
		KillOptions{Target: strconv.Itoa(os.Getppid()), Self: os.Getpid()})
	require.NoError(t, err)
	require.Len(t, plan.Actions, 1)
	assert.Contains(t, plan.Actions[0].Blocked, "parent of tw")
}

// The real tw process: planning against the real /proc with Self set to
// our own PID must block it. The killer is fake, so even a broken guard
// could not signal the test binary.
func TestKillRefusesItselfOnRealProc(t *testing.T) {
	k := &recordingKiller{}
	self := os.Getpid()
	plan, _, err := PlanKill(context.Background(), KillDeps{FS: platform.OSFS{}, Killer: k},
		KillOptions{Target: strconv.Itoa(self), Self: self})
	require.NoError(t, err)
	require.Len(t, plan.Actions, 1)
	assert.Contains(t, plan.Actions[0].Blocked, "tw itself")
	assert.Empty(t, plan.Runnable())
}

func TestKillNotFoundAndUsage(t *testing.T) {
	f := standardKill(t)
	for _, tt := range []struct {
		target string
		code   apperr.Code
	}{
		{"4242", apperr.CodeNotFound},
		{"work", apperr.CodeNotFound}, // a prefix is not a match
		{"WORKER", apperr.CodeNotFound},
		{"kworker/0:1", apperr.CodeUsage},
		{"/opt/app/worker", apperr.CodeUsage},
		{"", apperr.CodeUsage},
		{"0", apperr.CodeUsage},
	} {
		_, _, err := PlanKill(context.Background(), f.killDeps(&recordingKiller{}), KillOptions{Target: tt.target})
		require.Error(t, err, tt.target)
		assert.Equal(t, tt.code, apperr.CodeOf(err), tt.target)
	}
	_, _, err := PlanKill(context.Background(), f.killDeps(&recordingKiller{}), KillOptions{Target: "4242"})
	assert.Equal(t, apperr.ExitError, apperr.ExitCode(err), "not_found exits 1")
}

func TestKillSignalsAndWaits(t *testing.T) {
	f := standardKill(t)
	k := &recordingKiller{onSignal: f.exit} // the process exits when signalled
	plan, run, err := PlanKill(context.Background(), f.killDeps(k), KillOptions{Target: "100", Force: true})
	require.NoError(t, err)
	assert.Contains(t, plan.Summary, "SIGKILL")
	results := confirm.Execute(context.Background(), plan.Runnable(), run, nil)
	require.Len(t, results, 1)
	assert.Equal(t, confirm.StatusDone, results[0].Status, results[0].Error)
	assert.Equal(t, []string{"100 killed"}, k.signals())
}

func TestKillReportsSurvivor(t *testing.T) {
	f := standardKill(t)
	k := &recordingKiller{} // ignores SIGTERM
	plan, run, err := PlanKill(context.Background(), f.killDeps(k), KillOptions{Target: "101"})
	require.NoError(t, err)
	results := confirm.Execute(context.Background(), plan.Runnable(), run, nil)
	assert.Equal(t, confirm.StatusFailed, results[0].Status)
	assert.Contains(t, results[0].Error, "--force")
}

func TestKillStartTimeMismatchRefuses(t *testing.T) {
	f := standardKill(t)
	k := &recordingKiller{}
	plan, run, err := PlanKill(context.Background(), f.killDeps(k), KillOptions{Target: "100"})
	require.NoError(t, err)

	// Between planning and confirming the worker exits and its PID is
	// reused by an unrelated process with the same name.
	f.exit(100)
	f.kproc(100, 1, "worker", 'S', 99999, "/opt/app/worker")

	results := confirm.Execute(context.Background(), plan.Runnable(), run, nil)
	assert.Equal(t, confirm.StatusFailed, results[0].Status)
	assert.Contains(t, results[0].Error, "different process")
	assert.Empty(t, k.signals(), "the new process must not be signalled")
}

func TestKillExecutableChangeRefuses(t *testing.T) {
	f := standardKill(t)
	k := &recordingKiller{}
	plan, run, err := PlanKill(context.Background(), f.killDeps(k), KillOptions{Target: "101"})
	require.NoError(t, err)

	// Same PID and start time, but the process exec'd another program.
	f.kproc(101, 1, "worker", 'S', 101, "/usr/bin/other")

	results := confirm.Execute(context.Background(), plan.Runnable(), run, nil)
	assert.Equal(t, confirm.StatusFailed, results[0].Status)
	assert.Contains(t, results[0].Error, "different process")
	assert.Empty(t, k.signals())
}

func TestKillProcessAlreadyGone(t *testing.T) {
	f := standardKill(t)
	k := &recordingKiller{}
	plan, run, err := PlanKill(context.Background(), f.killDeps(k), KillOptions{Target: "100"})
	require.NoError(t, err)
	f.exit(100)
	results := confirm.Execute(context.Background(), plan.Runnable(), run, nil)
	assert.Equal(t, confirm.StatusDone, results[0].Status)
	assert.Empty(t, k.signals())
}

// Only "the process is gone" counts as done; any other problem reading
// it is reported, and nothing is sent.
func TestKillReadErrorIsReported(t *testing.T) {
	f := standardKill(t)
	k := &recordingKiller{}
	plan, run, err := PlanKill(context.Background(), f.killDeps(k), KillOptions{Target: "100"})
	require.NoError(t, err)
	stat := filepath.Join(f.root, "proc", "100", "stat")
	require.NoError(t, os.Remove(stat))
	require.NoError(t, os.Mkdir(stat, 0o750)) // reading a directory fails, but not with "not exist"

	results := confirm.Execute(context.Background(), plan.Runnable(), run, nil)
	assert.Equal(t, confirm.StatusFailed, results[0].Status)
	assert.Contains(t, results[0].Error, "nothing sent")
	assert.Empty(t, k.signals())
}

// Another user's process: kill(2) says EPERM, which SystemKiller turns
// into permission_denied; the outcome then exits 4 with the sudo hint.
func TestKillOtherUsersProcessIsPermissionDenied(t *testing.T) {
	f := standardKill(t)
	k := &recordingKiller{err: apperr.Wrap(apperr.CodePermissionDenied, syscall.EPERM, "not allowed to signal pid 100")}
	plan, run, err := PlanKill(context.Background(), f.killDeps(k), KillOptions{Target: "100"})
	require.NoError(t, err)
	outcome := confirm.NewOutcome(plan, false, confirm.Execute(context.Background(), plan.Runnable(), run, nil))
	require.Error(t, outcome.Err())
	assert.Equal(t, apperr.CodePermissionDenied, apperr.CodeOf(outcome.Err()))
	assert.Equal(t, apperr.ExitPermissionDenied, apperr.ExitCode(outcome.Err()))
}

// startSleep starts a `sleep 60` child that only this test owns, and reaps
// it at the end. Wait runs once, in the background.
func startSleep(t *testing.T) (*exec.Cmd, <-chan struct{}) {
	t.Helper()
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("sleep not installed")
	}
	cmd := exec.CommandContext(t.Context(), "sleep", "60")
	require.NoError(t, cmd.Start())
	// exited is closed once the child is reaped. A closed channel can be
	// received from any number of times, so the test and the cleanup can
	// both wait on it.
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-exited
	})
	return cmd, exited
}

// TestKillDryRunSendsNothing is the dry-run guarantee, against a real child
// and the real killer: the plan is built and decided, and the child lives.
func TestKillDryRunSendsNothing(t *testing.T) {
	cmd, done := startSleep(t)
	pid := cmd.Process.Pid
	plan, run, err := PlanKill(context.Background(), KillDeps{FS: platform.OSFS{}, Killer: ports.SystemKiller{}},
		KillOptions{Target: strconv.Itoa(pid), Force: true, Self: os.Getpid()})
	require.NoError(t, err)
	require.Len(t, plan.Runnable(), 1)

	decision, chosen, err := confirm.Decide(context.Background(), plan, confirm.Options{DryRun: true, Yes: true})
	require.NoError(t, err)
	assert.Equal(t, confirm.DryRun, decision)
	assert.Empty(t, chosen)
	_ = run // never called on the dry-run path

	select {
	case <-done:
		t.Fatal("the child exited: dry-run must not signal")
	case <-time.After(200 * time.Millisecond):
	}
	assert.NoError(t, cmd.Process.Signal(syscall.Signal(0)), "still alive")
}

// --yes kills a real child (by PID, never by a name other processes share).
func TestKillYesKillsChild(t *testing.T) {
	cmd, done := startSleep(t)
	pid := cmd.Process.Pid
	plan, run, err := PlanKill(context.Background(), KillDeps{FS: platform.OSFS{}, Killer: ports.SystemKiller{}},
		KillOptions{Target: strconv.Itoa(pid), Self: os.Getpid()})
	require.NoError(t, err)
	assert.Contains(t, plan.Actions[0].Description, "Send SIGTERM to sleep (pid "+strconv.Itoa(pid))

	decision, chosen, err := confirm.Decide(context.Background(), plan, confirm.Options{Yes: true})
	require.NoError(t, err)
	require.Equal(t, confirm.Proceed, decision)
	results := confirm.Execute(context.Background(), chosen, run, nil)
	require.Len(t, results, 1)
	assert.Equal(t, confirm.StatusDone, results[0].Status, results[0].Error)

	select {
	case <-done:
		assert.False(t, cmd.ProcessState.Success(), "sleep was terminated by a signal")
	case <-time.After(5 * time.Second):
		t.Fatal("the child is still running")
	}
}
