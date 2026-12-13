package platform_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/platform/platformtest"
)

func TestOSFSRoot(t *testing.T) {
	root := t.TempDir() // removed automatically when the test ends
	require.NoError(t, os.MkdirAll(filepath.Join(root, "proc"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(root, "proc", "loadavg"), []byte("0.5 0.4 0.3"), 0o600))

	fsys := platform.OSFS{Root: root}
	b, err := fsys.ReadFile("/proc/loadavg")
	require.NoError(t, err)
	assert.Equal(t, "0.5 0.4 0.3", string(b))
}

// CreateExclusive never replaces anything: not a file, not a symlink (even
// a dangling one, which would otherwise be written through).
func TestCreateExclusive(t *testing.T) {
	dir := t.TempDir()
	fsys := platform.OSFS{}

	p := filepath.Join(dir, "new")
	require.NoError(t, fsys.CreateExclusive(p, []byte("hello"), 0o600))
	data, err := os.ReadFile(p)
	require.NoError(t, err)
	assert.Equal(t, "hello", string(data))

	err = fsys.CreateExclusive(p, []byte("again"), 0o600)
	require.ErrorIs(t, err, fs.ErrExist)
	data, _ = os.ReadFile(p)
	assert.Equal(t, "hello", string(data), "existing file untouched")

	link := filepath.Join(dir, "link")
	target := filepath.Join(dir, "target")
	require.NoError(t, os.Symlink(target, link))
	require.ErrorIs(t, fsys.CreateExclusive(link, []byte("x"), 0o600), fs.ErrExist)
	assert.NoFileExists(t, target, "nothing written through the symlink")
}

func TestRecordingFSRecordsMutations(t *testing.T) {
	rec := &platformtest.RecordingFS{FS: platform.OSFS{Root: t.TempDir()}}
	_, _ = rec.ReadDir("/") // reads are not recorded
	require.NoError(t, rec.MkdirAll("/a", 0o750))
	require.NoError(t, rec.WriteFile("/a/f", []byte("x"), 0o600))
	require.NoError(t, rec.RemoveAll("/a"))
	assert.Equal(t, []string{"mkdir /a", "write /a/f", "remove /a"}, rec.Mutations())
}

func TestExecRunner(t *testing.T) {
	r := platform.ExecRunner{}
	ctx := context.Background()

	out, err := r.Output(ctx, platform.Cmd{Name: "sh", Args: []string{"-c", "echo hi"}})
	require.NoError(t, err)
	assert.Equal(t, "hi\n", string(out))

	_, err = r.Output(ctx, platform.Cmd{Name: "sh", Args: []string{"-c", "echo nope >&2; exit 3"}})
	var ce *platform.CmdError
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, 3, ce.ExitCode)
	assert.Equal(t, "sh: nope", ce.Error())
}

// A detached command has its own session (no controlling terminal) and
// reads stdin from /dev/null.
func TestExecRunnerDetach(t *testing.T) {
	// Field 6 of /proc/<pid>/stat is the session ID.
	script := `read -r _ _ _ _ _ sid _ < /proc/$$/stat; echo "$$ $sid"; readlink /proc/$$/fd/0`
	out, err := platform.ExecRunner{}.Output(context.Background(),
		platform.Cmd{Name: "sh", Args: []string{"-c", script}, Detach: true})
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	require.Len(t, lines, 2, string(out))
	ids := strings.Fields(lines[0])
	require.Len(t, ids, 2)
	assert.Equal(t, ids[0], ids[1], "session leader: setsid ran")
	assert.Equal(t, os.DevNull, lines[1])
}

// When the deadline hits, the whole process group dies, and Output returns
// even though a background child held stdout open (as ssh does under git).
func TestExecRunnerDetachKillsProcessGroup(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := platform.ExecRunner{}.Output(ctx,
		platform.Cmd{Name: "sh", Args: []string{"-c", "sleep 30 & sleep 30"}, Detach: true})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, time.Since(start), 5*time.Second)
}

func TestExecRunnerHonoursCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // already cancelled: the command must not run to completion
	_, err := platform.ExecRunner{}.Output(ctx, platform.Cmd{Name: "sleep", Args: []string{"5"}})
	assert.ErrorIs(t, err, context.Canceled)
}

func TestFakeRunner(t *testing.T) {
	f := &platformtest.FakeRunner{Responses: map[string]platformtest.Response{
		"git status": {Stdout: "clean"},
		"apt-get -s": {ExitCode: 100, Stderr: "E: lock"},
	}}
	out, err := f.Output(context.Background(), platform.Cmd{Name: "git", Args: []string{"status"}})
	require.NoError(t, err)
	assert.Equal(t, "clean", string(out))

	_, err = f.Output(context.Background(), platform.Cmd{Name: "apt-get", Args: []string{"-s"}})
	assert.EqualError(t, err, "apt-get: E: lock")

	_, err = f.Output(context.Background(), platform.Cmd{Name: "rm", Args: []string{"-rf", "/"}})
	assert.Error(t, err, "unknown commands must fail")
	assert.Equal(t, []string{"git status", "apt-get -s", "rm -rf /"}, f.Calls())
}

func fakeDeps(uid int, env map[string]string) platform.IdentityDeps {
	return platform.IdentityDeps{
		Getuid: func() int { return uid },
		Getenv: func(k string) string { return env[k] },
		Lookup: func(name string) (*user.User, error) {
			if name == "alice" || name == "1000" {
				return &user.User{Username: "alice", HomeDir: "/home/alice"}, nil
			}
			return nil, errors.New("no such user")
		},
		Home: func() (string, error) { return env["HOME"], nil },
	}
}

func TestCurrentIdentity(t *testing.T) {
	t.Run("normal user", func(t *testing.T) {
		id, err := platform.CurrentIdentity(fakeDeps(1000, map[string]string{"HOME": "/home/alice", "USER": "alice"}))
		require.NoError(t, err)
		assert.False(t, id.IsRoot)
		assert.Equal(t, "/home/alice", id.Home)
	})
	t.Run("sudo resolves the invoking user's home", func(t *testing.T) {
		id, err := platform.CurrentIdentity(fakeDeps(0, map[string]string{"HOME": "/root", "SUDO_USER": "alice"}))
		require.NoError(t, err)
		assert.True(t, id.IsRoot)
		assert.Equal(t, "alice", id.SudoUser)
		assert.Equal(t, "/home/alice", id.Home)
		// root's XDG vars must not leak into the user's paths
		assert.Equal(t, "/home/alice/.config", id.ConfigDir(func(string) string { return "/root/.xdg" }))
	})
	t.Run("plain root login", func(t *testing.T) {
		id, err := platform.CurrentIdentity(fakeDeps(0, map[string]string{"HOME": "/root", "USER": "root"}))
		require.NoError(t, err)
		assert.Equal(t, "/root", id.Home)
		assert.Empty(t, id.SudoUser)
	})
	t.Run("unknown sudo user is an error", func(t *testing.T) {
		_, err := platform.CurrentIdentity(fakeDeps(0, map[string]string{"SUDO_USER": "mallory"}))
		assert.Error(t, err)
	})
}

func TestExpandHome(t *testing.T) {
	id := platform.Identity{Home: "/home/alice"}
	assert.Equal(t, "/home/alice", id.ExpandHome("~"))
	assert.Equal(t, "/home/alice/projects", id.ExpandHome("~/projects"))
	assert.Equal(t, "/mnt/code", id.ExpandHome("/mnt/code"))
	assert.Equal(t, "~bob/x", id.ExpandHome("~bob/x"))
}
