package platform

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Cmd describes an external command to run.
type Cmd struct {
	Name string   // program, looked up in $PATH
	Args []string // arguments (never passed through a shell)
	Dir  string   // working directory; "" = current
	Env  []string // extra "KEY=value" entries added to the environment
	// Unset names variables removed from the inherited environment (before
	// Env is added), e.g. GIT_DIR, which a git hook exports for its own
	// repository and which would point every git call at that repository.
	Unset []string
	// Detach runs the command in a new session (setsid), so it has no
	// controlling terminal, with stdin from /dev/null: nothing it starts
	// (ssh asking for a passphrase or to trust a host key) can read from the
	// user's terminal and wait forever. When ctx ends, the whole process
	// group is killed, not only the command, and Output returns soon after
	// even if a leftover child still holds its stdout.
	Detach bool
}

func (c Cmd) String() string {
	return strings.TrimSpace(c.Name + " " + strings.Join(c.Args, " "))
}

// Runner runs external commands (git, apt-get, journalctl...). Tools depend on
// this interface, so tests can pass a fake that returns canned output and
// records what *would* have run, without executing anything.
type Runner interface {
	// Output runs the command and returns its stdout. A non-zero exit status
	// is returned as a *CmdError carrying stderr.
	Output(ctx context.Context, c Cmd) ([]byte, error)
	// LookPath reports where a program is installed, like `command -v`.
	LookPath(name string) (string, error)
}

// CmdError is returned when a command exits non-zero.
type CmdError struct {
	Cmd      Cmd
	ExitCode int
	Stderr   string
	Err      error
}

func (e *CmdError) Error() string {
	msg := strings.TrimSpace(e.Stderr)
	if msg == "" {
		msg = e.Err.Error()
	}
	return fmt.Sprintf("%s: %s", e.Cmd.Name, msg)
}

func (e *CmdError) Unwrap() error { return e.Err }

// detachWaitDelay bounds how long Output waits for a detached command's
// output pipes to close after it exited or was killed.
const detachWaitDelay = 2 * time.Second

// ExecRunner runs real processes with os/exec.
type ExecRunner struct{}

var _ Runner = ExecRunner{}

// Output implements Runner.
func (ExecRunner) Output(ctx context.Context, c Cmd) ([]byte, error) {
	// CommandContext kills the process if ctx is cancelled (e.g. Ctrl-C),
	// so a hung `git fetch` can't block tw forever.
	cmd := exec.CommandContext(ctx, c.Name, c.Args...)
	cmd.Dir = c.Dir
	if len(c.Env) > 0 || len(c.Unset) > 0 {
		env := slices.DeleteFunc(cmd.Environ(), func(kv string) bool {
			k, _, _ := strings.Cut(kv, "=")
			return slices.Contains(c.Unset, k)
		})
		env = append(env, c.Env...)
		cmd.Env = env
	}
	if c.Detach {
		devNull, err := os.Open(os.DevNull)
		if err != nil {
			return nil, err
		}
		defer devNull.Close()
		cmd.Stdin = devNull
		// Setsid also makes the command a process group leader, so -pid
		// names its group: git and the ssh it started.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
		cmd.WaitDelay = detachWaitDelay
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		code := -1
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			code = exitErr.ExitCode()
		}
		// If the context was cancelled, report that instead of "signal: killed".
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return stdout.Bytes(), &CmdError{Cmd: c, ExitCode: code, Stderr: stderr.String(), Err: err}
	}
	return stdout.Bytes(), nil
}

// LookPath implements Runner.
func (ExecRunner) LookPath(name string) (string, error) { return exec.LookPath(name) }
