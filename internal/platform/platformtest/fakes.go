// Package platformtest provides fakes of the platform interfaces for tests.
package platformtest

import (
	"context"
	"fmt"
	"io/fs"
	"os/exec"
	"sync"

	"github.com/shariffcc/toolwright/internal/platform"
)

// Response is the canned result for one command.
type Response struct {
	Stdout   string
	Stderr   string
	ExitCode int // non-zero makes Output return a *platform.CmdError
}

// FakeRunner returns canned output for known commands and records every call.
// Unknown commands fail, so a test can never accidentally depend on what is
// installed on the developer's machine.
type FakeRunner struct {
	// Responses is keyed by the full command line, e.g. "git status --porcelain".
	Responses map[string]Response
	// Installed lists programs LookPath should find.
	Installed map[string]bool

	mu    sync.Mutex // guards calls: tools may run commands from several goroutines
	calls []platform.Cmd
}

var _ platform.Runner = (*FakeRunner)(nil)

// Output implements platform.Runner.
func (f *FakeRunner) Output(_ context.Context, c platform.Cmd) ([]byte, error) {
	f.mu.Lock()
	f.calls = append(f.calls, c)
	f.mu.Unlock()

	resp, ok := f.Responses[c.String()]
	if !ok {
		return nil, &platform.CmdError{Cmd: c, ExitCode: 127, Err: fmt.Errorf("fake: unexpected command %q", c.String())}
	}
	if resp.ExitCode != 0 {
		return []byte(resp.Stdout), &platform.CmdError{
			Cmd: c, ExitCode: resp.ExitCode, Stderr: resp.Stderr,
			Err: fmt.Errorf("exit status %d", resp.ExitCode),
		}
	}
	return []byte(resp.Stdout), nil
}

// LookPath implements platform.Runner.
func (f *FakeRunner) LookPath(name string) (string, error) {
	if f.Installed[name] {
		return "/usr/bin/" + name, nil
	}
	return "", &exec.Error{Name: name, Err: exec.ErrNotFound}
}

// Calls returns the commands run so far, as strings.
func (f *FakeRunner) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock() // defer runs when the function returns, even on panic
	out := make([]string, len(f.calls))
	for i, c := range f.calls {
		out[i] = c.String()
	}
	return out
}

// Cmds returns the commands run so far, with their options (Env, Detach).
func (f *FakeRunner) Cmds() []platform.Cmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]platform.Cmd(nil), f.calls...)
}

// RecordingFS wraps another FS and records every mutating call. Dry-run tests
// assert that Mutations() is empty: proof that nothing was changed.
type RecordingFS struct {
	platform.FS // embedded: all read methods pass straight through

	mu        sync.Mutex
	mutations []string
}

var _ platform.FS = (*RecordingFS)(nil)

func (r *RecordingFS) record(op, name string) {
	r.mu.Lock()
	r.mutations = append(r.mutations, op+" "+name)
	r.mu.Unlock()
}

// WriteFile records, then delegates.
func (r *RecordingFS) WriteFile(name string, data []byte, perm fs.FileMode) error {
	r.record("write", name)
	return r.FS.WriteFile(name, data, perm)
}

// CreateExclusive records, then delegates.
func (r *RecordingFS) CreateExclusive(name string, data []byte, perm fs.FileMode) error {
	r.record("create", name)
	return r.FS.CreateExclusive(name, data, perm)
}

// MkdirAll records, then delegates.
func (r *RecordingFS) MkdirAll(name string, perm fs.FileMode) error {
	r.record("mkdir", name)
	return r.FS.MkdirAll(name, perm)
}

// RemoveAll records, then delegates.
func (r *RecordingFS) RemoveAll(name string) error {
	r.record("remove", name)
	return r.FS.RemoveAll(name)
}

// Mutations returns the recorded mutating operations.
func (r *RecordingFS) Mutations() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.mutations...)
}
