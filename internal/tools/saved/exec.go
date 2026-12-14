package saved

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"syscall"
)

// Shell runs every saved command. POSIX sh (dash on Debian and Ubuntu),
// not the user's login shell, so a template means the same thing on every
// machine.
const Shell = "/bin/sh"

// ArgZero is $0 inside the script.
const ArgZero = "tw"

// CaptureLimit is how much of stdout and of stderr --json keeps.
const CaptureLimit = 1 << 20 // 1 MiB

// Stdio is where the command's input and output go.
type Stdio struct {
	In  io.Reader
	Out io.Writer
	Err io.Writer
}

// command builds sh -c -- <script> tw <values...>. The values are
// separate arguments: the shell sees them only as $1, $2…, never as script
// text. The "--" ends sh's own options, so a script that starts with "-"
// or "+" (a template like "-mytool {x}" without a prefix) is run as a
// command instead of being read as options such as -n (run nothing).
func command(ctx context.Context, r Resolved, s Stdio) *exec.Cmd {
	args := append([]string{"-c", "--", r.Script, ArgZero}, r.Args...)
	cmd := exec.CommandContext(ctx, Shell, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = s.In, s.Out, s.Err
	// On Ctrl-C the terminal already sends SIGINT to the command (it runs
	// in the same foreground process group), and tw's own context is
	// cancelled too. The default would then SIGKILL the command; instead
	// tw does nothing and waits, so the command can clean up and exit on
	// its own terms, as it would without tw in between.
	cmd.Cancel = func() error { return nil }
	return cmd
}

// Exec runs the command with the given stdin/stdout/stderr (the terminal,
// for `tw run`) and returns its exit status. A command killed by a signal
// gets 128+signal, like in a shell. err is set only when the command could
// not be started at all.
func Exec(ctx context.Context, r Resolved, s Stdio) (int, error) {
	cmd := command(ctx, r, s)
	runErr := cmd.Run()
	// ProcessState is set whenever the command ran, even if Run returned an
	// error (a non-zero status is an error to os/exec). Only when it is nil
	// did the command fail to start.
	if cmd.ProcessState == nil {
		return -1, runErr
	}
	return exitStatus(cmd.ProcessState), nil
}

func exitStatus(ps *os.ProcessState) int {
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok {
		if ws.Signaled() {
			return 128 + int(ws.Signal())
		}
		return ws.ExitStatus()
	}
	return -1
}

// Captured is the result of running a command with its output kept
// (`tw run --json`).
type Captured struct {
	ExitCode        int    `json:"exit_code"`
	Stdout          string `json:"stdout"`
	Stderr          string `json:"stderr"`
	StdoutTruncated bool   `json:"stdout_truncated"`
	StderrTruncated bool   `json:"stderr_truncated"`
}

// Capture runs the command and keeps the first limit bytes of stdout and
// of stderr. Output beyond that is read and dropped, so the command never
// blocks on a full pipe.
func Capture(ctx context.Context, r Resolved, stdin io.Reader, limit int) (Captured, error) {
	out, errb := &capBuffer{max: limit}, &capBuffer{max: limit}
	code, err := Exec(ctx, r, Stdio{In: stdin, Out: out, Err: errb})
	if err != nil {
		return Captured{}, err
	}
	return Captured{
		ExitCode: code,
		Stdout:   out.buf.String(), StdoutTruncated: out.truncated,
		Stderr: errb.buf.String(), StderrTruncated: errb.truncated,
	}, nil
}

// capBuffer is an io.Writer that keeps at most max bytes.
type capBuffer struct {
	buf       bytes.Buffer
	max       int
	truncated bool
}

func (c *capBuffer) Write(p []byte) (int, error) {
	room := c.max - c.buf.Len()
	switch {
	case room <= 0:
		c.truncated = c.truncated || len(p) > 0
	case len(p) > room:
		c.buf.Write(p[:room])
		c.truncated = true
	default:
		c.buf.Write(p)
	}
	// Report everything as written: the rest is dropped on purpose.
	return len(p), nil
}
