package doctor

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/dockerx"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/platform/platformtest"
)

type fakeDocker struct {
	v   dockerx.Version
	err error
}

func (f fakeDocker) Version(context.Context) (dockerx.Version, error) { return f.v, f.err }
func (f fakeDocker) Socket() string                                   { return "/var/run/docker.sock" }

func baseDeps(t *testing.T) Deps {
	t.Helper()
	root := t.TempDir()
	fsys := platform.OSFS{Root: root}
	require.NoError(t, fsys.MkdirAll("/etc", 0o750))
	require.NoError(t, fsys.WriteFile("/etc/os-release", []byte("ID=debian\nVERSION_ID=\"12\"\nPRETTY_NAME=\"Debian GNU/Linux 12 (bookworm)\"\n"), 0o600))
	require.NoError(t, fsys.MkdirAll("/home/alice/.local/state", 0o750))
	writable = func(string) error { return nil }
	t.Cleanup(func() { writable = defaultWritable })

	return Deps{
		FS:         fsys,
		Runner:     &platformtest.FakeRunner{Installed: map[string]bool{"git": true, "sudo": true, "apt-get": true, "journalctl": true}},
		Docker:     fakeDocker{v: dockerx.Version{Version: "29.1.3", APIVersion: "1.52"}},
		Identity:   platform.Identity{Username: "alice", Home: "/home/alice"},
		Groups:     func() ([]string, error) { return []string{"alice", "sudo"}, nil },
		ConfigPath: "/home/alice/.config/toolwright/config.toml",
		StateDir:   "/home/alice/.local/state/toolwright",
	}
}

var defaultWritable = writable

func find(t *testing.T, r Report, name string) Check {
	t.Helper()
	for _, c := range r.Checks {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("check %q not found", name)
	return Check{}
}

func TestHealthyMachine(t *testing.T) {
	r := Run(context.Background(), baseDeps(t))
	assert.False(t, r.Failed())
	assert.Equal(t, StatusOK, find(t, r, "operating system").Status)
	assert.Equal(t, StatusOK, find(t, r, "docker").Status)
	assert.Equal(t, StatusOK, find(t, r, "privileges").Status)
	assert.Equal(t, StatusInfo, find(t, r, "config file").Status, "no file yet: defaults")
	assert.Equal(t, StatusInfo, find(t, r, "snap").Status, "missing snap is fine")
}

func TestProblemsAreReportedWithFixes(t *testing.T) {
	d := baseDeps(t)
	d.ConfigErr = errors.New("general.color must be auto, always or never")
	d.Docker = fakeDocker{err: apperr.New(apperr.CodePermissionDenied, "no access")}
	d.Runner = &platformtest.FakeRunner{Installed: map[string]bool{"sudo": true}}

	r := Run(context.Background(), d)
	assert.True(t, r.Failed(), "invalid config is a failure")

	docker := find(t, r, "docker")
	assert.Equal(t, StatusWarn, docker.Status)
	assert.Contains(t, docker.Fix, "usermod -aG docker alice")

	git := find(t, r, "git")
	assert.Equal(t, StatusWarn, git.Status)
	assert.Equal(t, "sudo apt install git", git.Fix)
}

func TestDockerNotInstalledIsInfo(t *testing.T) {
	d := baseDeps(t)
	d.Docker = fakeDocker{err: dockerx.ErrUnavailable}
	assert.Equal(t, StatusInfo, find(t, Run(context.Background(), d), "docker").Status)
}

func TestRunningUnderSudo(t *testing.T) {
	d := baseDeps(t)
	d.Identity = platform.Identity{IsRoot: true, SudoUser: "alice", Home: "/home/alice"}
	c := find(t, Run(context.Background(), d), "privileges")
	assert.Equal(t, StatusInfo, c.Status)
	assert.Contains(t, c.Detail, "via sudo")
}

func TestUnwritableStateDirFails(t *testing.T) {
	d := baseDeps(t)
	writable = func(string) error { return errors.New("read-only") }
	c := find(t, Run(context.Background(), d), "audit log directory")
	assert.Equal(t, StatusFail, c.Status)
}
