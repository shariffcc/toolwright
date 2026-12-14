package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/testutil"
)

// procKillSamplePlan is what `tw proc kill node` plans with two node
// processes and a zombie one.
func procKillSamplePlan() confirm.Plan {
	return confirm.Plan{Tool: "proc", Summary: "stop node (SIGTERM)", Actions: []confirm.Action{
		{ID: "proc.kill.pid-4242", Kind: confirm.KindKill, Target: "pid 4242", Description: "Send SIGTERM to node (pid 4242, user you)"},
		{ID: "proc.kill.pid-4310", Kind: confirm.KindKill, Target: "pid 4310", Description: "Send SIGTERM to node (pid 4310, user you)"},
		{ID: "proc.kill.pid-5120", Kind: confirm.KindKill, Target: "pid 5120", Description: "Send SIGTERM to node (pid 5120, user you)",
			Blocked: "already exited (zombie): its parent has not reaped it yet"},
	}}
}

func TestRenderProcKillGolden(t *testing.T) {
	plan := procKillSamplePlan()
	r, buf := plainRenderer()
	renderPlan(r, plan)
	renderResults(r, plan, confirm.NewOutcome(plan, false, []confirm.Result{
		{ID: "proc.kill.pid-4242", Status: confirm.StatusDone},
		{ID: "proc.kill.pid-4310", Status: confirm.StatusFailed, Error: "still running after SIGTERM; retry with --force to send SIGKILL"},
		{ID: "proc.kill.pid-5120", Status: confirm.StatusSkipped, Error: "already exited (zombie): its parent has not reaped it yet"},
	}))
	testutil.Golden(t, "proc_kill_plain", buf.Bytes())

	var js bytes.Buffer
	require.NoError(t, output.WriteJSON(&js, output.NewEnvelope("proc", "dev", confirm.NewOutcome(plan, true, nil), nil, nil)))
	testutil.Golden(t, "proc_kill_json", js.Bytes())
}

// procKillChild starts a `sleep 60` that only this test owns and reaps it
// at the end. The returned channel is closed once it has exited.
func procKillChild(t *testing.T) (*exec.Cmd, <-chan struct{}) {
	t.Helper()
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("sleep not installed")
	}
	cmd := exec.CommandContext(t.Context(), "sleep", "60")
	require.NoError(t, cmd.Start())
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-exited
	})
	return cmd, exited
}

func procKillOutcome(t *testing.T, out string) confirm.Outcome {
	t.Helper()
	var env struct {
		Tool string          `json:"tool"`
		Data confirm.Outcome `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env), out)
	assert.Equal(t, "proc", env.Tool)
	return env.Data
}

// --dry-run shows the plan and sends nothing: the child is still alive.
func TestProcKillDryRunKeepsChild(t *testing.T) {
	isolate(t)
	cmd, exited := procKillChild(t)
	pid := strconv.Itoa(cmd.Process.Pid)

	code, out, _ := run(t, "proc", "kill", pid, "--force", "--dry-run", "--json")
	require.Equal(t, apperr.ExitOK, code, out)
	o := procKillOutcome(t, out)
	assert.True(t, o.DryRun)
	require.Len(t, o.Plan.Actions, 1)
	assert.Equal(t, "proc.kill.pid-"+pid, o.Plan.Actions[0].ID)
	assert.Empty(t, o.Plan.Actions[0].Blocked)
	assert.Empty(t, o.Results)

	select {
	case <-exited:
		t.Fatal("the child exited: --dry-run must not signal")
	case <-time.After(200 * time.Millisecond):
	}
	assert.NoError(t, cmd.Process.Signal(syscall.Signal(0)), "still alive")
}

// --yes signals our own child by PID and reports that it exited.
func TestProcKillYesKillsChild(t *testing.T) {
	isolate(t)
	cmd, exited := procKillChild(t)
	pid := strconv.Itoa(cmd.Process.Pid)

	code, out, errOut := run(t, "proc", "kill", pid, "--yes", "--json")
	require.Equal(t, apperr.ExitOK, code, out+errOut)
	o := procKillOutcome(t, out)
	require.Len(t, o.Results, 1)
	assert.Equal(t, confirm.StatusDone, o.Results[0].Status, o.Results[0].Error)

	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("the child is still running")
	}
}

// A name plans one action per process with exactly that name. Other `sleep`
// processes on the machine may match too, so this only checks that ours are
// there, and only with --dry-run.
func TestProcKillByNameDryRun(t *testing.T) {
	isolate(t)
	a, _ := procKillChild(t)
	b, _ := procKillChild(t)

	code, out, _ := run(t, "proc", "kill", "sleep", "--dry-run", "--json")
	require.Equal(t, apperr.ExitOK, code, out)
	o := procKillOutcome(t, out)
	var targets []string
	for _, act := range o.Plan.Actions {
		targets = append(targets, act.Target)
	}
	assert.Contains(t, targets, "pid "+strconv.Itoa(a.Process.Pid))
	assert.Contains(t, targets, "pid "+strconv.Itoa(b.Process.Pid))
	assert.NoError(t, a.Process.Signal(syscall.Signal(0)))
	assert.NoError(t, b.Process.Signal(syscall.Signal(0)))
}

// PID 1, the test binary itself ("tw itself" here) and its parent (go
// test, standing in for the user's shell) are blocked. Only
// --dry-run is used, so even a broken guard could not signal them.
func TestProcKillRefusesInitItselfAndParent(t *testing.T) {
	isolate(t)
	for pid, reason := range map[int]string{1: "PID 1", os.Getpid(): "tw itself", os.Getppid(): "parent of tw"} {
		code, out, _ := run(t, "proc", "kill", strconv.Itoa(pid), "--dry-run", "--json")
		require.Equal(t, apperr.ExitOK, code, out)
		o := procKillOutcome(t, out)
		require.Len(t, o.Plan.Actions, 1)
		assert.Contains(t, o.Plan.Actions[0].Blocked, reason)
		assert.Empty(t, o.Results)
	}
}

func TestProcKillNotFoundAndUsage(t *testing.T) {
	isolate(t)
	code, out, _ := run(t, "proc", "kill", "tw-no-such-process-name", "--json")
	assert.Equal(t, apperr.ExitError, code)
	assert.Contains(t, out, `"not_found"`)

	code, _, _ = run(t, "proc", "kill", "/usr/bin/sleep")
	assert.Equal(t, apperr.ExitUsage, code, "a path is not a name")
	code, _, _ = run(t, "proc", "kill", "1", "2")
	assert.Equal(t, apperr.ExitUsage, code)
}
