package platform

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// Cmd describes an external command to run.
type Cmd struct {
	Name string   // program, looked up in $PATH
	Args []string // arguments (never passed through a shell)
	Dir  string   // working directory; "" = current
	Env  []string // extra "KEY=value" entries added to the environment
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

// ExecRunner runs real processes with os/exec.
type ExecRunner struct{}

var _ Runner = ExecRunner{}

// Output implements Runner.
func (ExecRunner) Output(ctx context.Context, c Cmd) ([]byte, error) {
	// CommandContext kills the process if ctx is cancelled (e.g. Ctrl-C),
	// so a hung `git fetch` can't block tw forever.
	cmd := exec.CommandContext(ctx, c.Name, c.Args...)
	cmd.Dir = c.Dir
	if len(c.Env) > 0 {
		cmd.Env = append(cmd.Environ(), c.Env...)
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
