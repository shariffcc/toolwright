package cli

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/platform/platformtest"
	"github.com/shariffcc/toolwright/internal/testutil"
	"github.com/shariffcc/toolwright/internal/tools/snapshot"
)

// snapshotFake is a fake machine: a root folder for every file tw reads
// and canned output for every command it runs. Nothing of the host is
// read, and DOCKER_HOST points at a socket that does not exist.
type snapshotFake struct {
	root   string
	runner *platformtest.FakeRunner
}

const (
	snapshotDpkgKey   = "dpkg-query -W -f=${binary:Package}\t${Version}\t${db:Status-Status}"
	snapshotUnitFiles = "systemctl --no-pager list-unit-files --type=service --output=json"
	snapshotUnits     = "systemctl --no-pager list-units --output=json --type=service --all"
)

func snapshotNewFake(t *testing.T) *snapshotFake {
	t.Helper()
	isolate(t)
	t.Setenv("DOCKER_HOST", "unix://"+filepath.Join(t.TempDir(), "none.sock"))
	root := testutil.BootedFS(t).Root
	write := func(name, content string) {
		p := filepath.Join(root, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(content), 0o644))
	}
	write("proc/sys/kernel/hostname", "box\n")
	write("proc/sys/kernel/osrelease", "6.1.0-18-amd64\n")
	write("proc/sys/net/ipv4/ip_local_port_range", "32768\t60999\n")
	write("proc/mounts", "/dev/sda2 / ext4 rw 0 0\nproc /proc proc rw 0 0\n")
	write("etc/passwd", "root:x:0:0:root:/root:/bin/bash\nme:x:1000:1000:Me:/home/me:/bin/zsh\n"+
		"daemon:x:1:1::/usr/sbin:/usr/sbin/nologin\n")
	write("proc/net/tcp", "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"+
		"   0: 00000000:0016 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 22826 1 0000000000000000 100 0 0 10 0\n")
	// A client UDP socket on an ephemeral port: not a service, left out.
	write("proc/net/udp", "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode ref pointer drops\n"+
		"   1: 00000000:A000 00000000:0000 07 00000000:00000000 00:00000000 00000000  1000        0 999 2 0000000000000000 0\n")

	runner := &platformtest.FakeRunner{
		Installed: map[string]bool{"systemctl": true, "dpkg-query": true, "crontab": true},
		Responses: map[string]platformtest.Response{
			snapshotDpkgKey:   {Stdout: "curl\t7.88.1-10\tinstalled\ngit\t1:2.39.2-1\tinstalled\nold\t1\tconfig-files\n"},
			snapshotUnitFiles: {Stdout: `[{"unit_file":"ssh.service","state":"enabled","preset":"enabled"}]`},
			snapshotUnits:     {Stdout: `[{"unit":"ssh.service","load":"loaded","active":"active","sub":"running","description":"OpenSSH"}]`},
			"systemctl --no-pager list-timers --all --output=json":        {Stdout: "[]"},
			"systemctl --user --no-pager list-timers --all --output=json": {Stdout: "[]"},
			"crontab -l": {Stdout: "0 3 * * * /usr/local/bin/backup\n"},
		},
	}
	return &snapshotFake{root: root, runner: runner}
}

func (f *snapshotFake) run(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	return runFake(t, platform.OSFS{Root: f.root}, f.runner, args...)
}

// dir is the snapshot folder as tw sees it, inside the fake root.
func (f *snapshotFake) dir() string {
	return filepath.Join(f.root, os.Getenv("XDG_STATE_HOME"), "toolwright", "snapshots")
}

func (f *snapshotFake) files(t *testing.T) []string {
	t.Helper()
	des, err := os.ReadDir(f.dir())
	if os.IsNotExist(err) {
		return nil
	}
	require.NoError(t, err)
	var names []string
	for _, de := range des {
		names = append(names, de.Name())
	}
	return names
}

func snapshotFixClock(t *testing.T, at time.Time) {
	t.Helper()
	old := snapshotNow
	snapshotNow = func() time.Time { return at }
	t.Cleanup(func() { snapshotNow = old })
}

func TestSnapshotSaveListDiffRm(t *testing.T) {
	f := snapshotNewFake(t)
	snapshotFixClock(t, time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC))

	code, out, stderr := f.run(t, "snapshot", "before", "--json")
	require.Equal(t, apperr.ExitOK, code, stderr+out)
	var saved struct {
		Data snapshotSaveResult `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &saved))
	assert.Equal(t, "20261214T090000Z-before.json", saved.Data.File)
	assert.Equal(t, 1, saved.Data.Counts["ports"], "the ephemeral UDP client socket is left out")
	assert.Equal(t, 2, saved.Data.Counts["packages"])
	assert.Equal(t, 1, saved.Data.Counts["services"])
	assert.Equal(t, 1, saved.Data.Counts["jobs"])
	assert.Equal(t, 2, saved.Data.Counts["users"])
	assert.Equal(t, []string{"containers"}, saved.Data.Skipped, "no docker: skipped, not empty")

	path := filepath.Join(f.dir(), "20261214T090000Z-before.json")
	fi, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
	content, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.NotContains(t, string(content), "PATH=", "no environment values")
	assert.NotContains(t, string(content), `"pid"`, "nothing volatile")

	// The same second again: a new file, never an overwrite.
	code, _, stderr = f.run(t, "snapshot", "before")
	require.Equal(t, apperr.ExitOK, code, stderr)
	assert.Equal(t, []string{"20261214T090000Z-before.json", "20261214T090001Z-before.json"}, f.files(t))
	again, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, content, again)

	code, out, _ = f.run(t, "snapshot", "list", "--json")
	require.Equal(t, apperr.ExitOK, code)
	var list struct {
		Data snapshotListResult `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &list))
	require.Len(t, list.Data.Snapshots, 2)
	assert.Equal(t, "before", list.Data.Snapshots[0].Name)

	// Nothing changed: diff --check against now passes.
	code, out, stderr = f.run(t, "snapshot", "diff", "--check", "--json")
	require.Equal(t, apperr.ExitOK, code, stderr+out)

	// A package upgrade and a new one: exit 3 with the details.
	f.runner.Responses[snapshotDpkgKey] = platformtest.Response{Stdout: "curl\t7.88.1-10+deb12u5\tinstalled\ngit\t1:2.39.2-1\tinstalled\njq\t1.6\tinstalled\n"}
	code, out, _ = f.run(t, "snapshot", "diff", "before", "--check", "--json")
	require.Equal(t, apperr.ExitCheckFailed, code, out)
	var diff struct {
		OK    bool          `json:"ok"`
		Data  snapshot.Diff `json:"data"`
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &diff))
	assert.Equal(t, "check_failed", diff.Error.Code)
	assert.Equal(t, 2, diff.Data.Changes)
	assert.Equal(t, "20261214T090001Z-before.json", diff.Data.From.File, "a shared name means the latest")
	assert.Empty(t, diff.Data.To.File, "B defaults to now")

	// Without --check a change is not an error.
	code, out, _ = f.run(t, "snapshot", "diff")
	assert.Equal(t, apperr.ExitOK, code)
	assert.Contains(t, out, "~ curl  7.88.1-10 → 7.88.1-10+deb12u5")
	assert.Contains(t, out, "+ jq  1.6")

	// Two saved snapshots: A vs B, no collecting.
	code, _, _ = f.run(t, "snapshot", "diff", "20261214T090000Z", "20261214T090001Z", "--check")
	assert.Equal(t, apperr.ExitOK, code)

	// rm: a shared name is ambiguous for a delete.
	code, _, _ = f.run(t, "snapshot", "rm", "before", "--yes")
	assert.Equal(t, apperr.ExitUsage, code)

	// --dry-run deletes nothing.
	code, out, _ = f.run(t, "snapshot", "rm", "20261214T090000Z-before.json", "--dry-run", "--json")
	require.Equal(t, apperr.ExitOK, code, out)
	assert.Contains(t, out, `"snapshot.rm.20261214t090000z-before.json"`)
	assert.Len(t, f.files(t), 2)

	// No TTY and no --yes: refused, nothing deleted.
	code, _, _ = f.run(t, "snapshot", "rm", "20261214T090000Z-before.json")
	assert.Equal(t, apperr.ExitAborted, code)
	assert.Len(t, f.files(t), 2)

	code, _, stderr = f.run(t, "snapshot", "rm", "20261214T090000Z", "--yes")
	require.Equal(t, apperr.ExitOK, code, stderr)
	assert.Equal(t, []string{"20261214T090001Z-before.json"}, f.files(t))

	code, _, _ = f.run(t, "snapshot", "rm", "nothing", "--yes")
	assert.Equal(t, apperr.ExitError, code)
}

func TestSnapshotDryRunSavesNothing(t *testing.T) {
	f := snapshotNewFake(t)
	code, out, stderr := f.run(t, "snapshot", "x", "--dry-run", "--json")
	require.Equal(t, apperr.ExitOK, code, stderr)
	assert.Contains(t, out, `"dry_run": true`)
	assert.Empty(t, f.files(t))
}

func TestSnapshotRejectsBadNames(t *testing.T) {
	f := snapshotNewFake(t)
	for _, name := range []string{"../evil", "a/b", ".x", "with space"} {
		code, _, _ := f.run(t, "snapshot", name)
		assert.Equal(t, apperr.ExitUsage, code, name)
	}
	assert.Empty(t, f.files(t))
}

func TestSnapshotDiffWithoutSnapshots(t *testing.T) {
	f := snapshotNewFake(t)
	code, out, _ := f.run(t, "snapshot", "diff", "--json")
	assert.Equal(t, apperr.ExitError, code)
	assert.Contains(t, out, "no snapshots yet")
}

// Without systemd, dpkg and docker: warnings, exit 0, sections skipped.
func TestSnapshotMissingPieces(t *testing.T) {
	f := snapshotNewFake(t)
	require.NoError(t, os.RemoveAll(filepath.Join(f.root, "run", "systemd")))
	f.runner.Installed = map[string]bool{}
	code, out, stderr := f.run(t, "snapshot", "--json")
	require.Equal(t, apperr.ExitOK, code, stderr)
	var env struct {
		Data     snapshotSaveResult `json:"data"`
		Warnings []string           `json:"warnings"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	assert.Equal(t, []string{"containers", "packages", "services"}, env.Data.Skipped)
	joined := strings.Join(env.Warnings, "\n")
	assert.Contains(t, joined, "packages skipped: dpkg-query is not installed")
	assert.Contains(t, joined, "services skipped: systemd is not running")
	assert.Contains(t, joined, "docker skipped")
}

func snapshotSampleDiff() snapshot.Diff {
	from := snapshot.Snapshot{
		TakenAt: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), Name: "before", Kernel: "6.1.0-18-amd64",
		Packages: []snapshot.Package{{Name: "curl", Version: "7.88.1-10"}, {Name: "telnet", Version: "0.17-44"}},
		Ports:    []snapshot.Port{{Proto: "tcp", Address: "0.0.0.0", Port: 22, Process: "sshd"}},
	}
	to := from
	to.TakenAt, to.Name, to.AsRoot = time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC), "", true
	to.Kernel = "6.1.0-21-amd64"
	to.Packages = []snapshot.Package{{Name: "curl", Version: "7.88.1-10+deb12u5"}, {Name: "jq", Version: "1.6-2.1"}}
	to.Ports = append(to.Ports, snapshot.Port{Proto: "tcp", Address: "127.0.0.1", Port: 5432, Process: "postgres"})
	to.Skip(snapshot.SectionContainers)
	from.Normalize()
	to.Normalize()
	d, _ := snapshot.Compare(from, to, snapshot.RefOf(from, "20261201T090000Z-before.json"), snapshot.RefOf(to, ""))
	return d
}

func TestRenderSnapshotGolden(t *testing.T) {
	r, buf := plainRenderer()
	renderSnapshotList(r, snapshotListResult{Dir: "/home/you/.local/state/toolwright/snapshots", Snapshots: []snapshot.Entry{
		{File: "20261201T090000Z-before.json", Name: "before", TakenAt: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), Size: 182_000},
		{File: "20261214T090000Z.json", TakenAt: time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC), AsRoot: true, Size: 190_500},
	}}, time.UTC)
	r.Blank()
	renderSnapshotDiff(r, snapshotSampleDiff())
	r.Blank()
	renderSnapshotSaved(r, snapshotSaveResult{
		File: "20261214T090000Z-before.json", Path: "/home/you/.local/state/toolwright/snapshots/20261214T090000Z-before.json",
		Counts: map[string]int{"kernel": 1, "ports": 4, "packages": 1712, "services": 96, "jobs": 12, "mounts": 3, "users": 2},
	})
	testutil.Golden(t, "snapshot_plain", buf.Bytes())

	var js bytes.Buffer
	require.NoError(t, output.WriteJSON(&js, output.NewEnvelope("snapshot", "dev", snapshotSampleDiff(), nil, nil)))
	testutil.Golden(t, "snapshot_json", js.Bytes())
}

func TestRenderSnapshotNoChanges(t *testing.T) {
	r, buf := plainRenderer()
	renderSnapshotDiff(r, snapshot.Diff{From: snapshot.Ref{File: "a.json"}})
	assert.Contains(t, buf.String(), "a.json → now")
	r2, buf2 := plainRenderer()
	renderSnapshotList(r2, snapshotListResult{Snapshots: []snapshot.Entry{}}, time.UTC)
	assert.Empty(t, buf2.String(), "the note goes to stderr")
	_ = r2
}

// Under sudo, every folder tw creates on the way (~/.local and
// ~/.local/state on a fresh account) and the file go to the user.
func TestSnapshotSudoChownsEveryCreatedFolder(t *testing.T) {
	isolate(t)
	home := t.TempDir()
	type call struct {
		path     string
		uid, gid int
	}
	var calls []call
	old := snapshotLchown
	snapshotLchown = func(p string, uid, gid int) error { calls = append(calls, call{p, uid, gid}); return nil }
	t.Cleanup(func() { snapshotLchown = old })

	env := map[string]string{"SUDO_UID": "1000", "SUDO_GID": "1001"}
	a := &app{
		fs: platform.OSFS{}, getenv: func(k string) string { return env[k] },
		id:  platform.Identity{Home: home, SudoUser: "me", IsRoot: true},
		log: slog.New(slog.DiscardHandler),
	}
	dir := snapshot.Dir(a.id.StateDir(a.getenv))
	path, err := a.snapshotWrite(dir, snapshot.Snapshot{TakenAt: time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)})
	require.NoError(t, err)
	want := []call{
		{filepath.Join(home, ".local"), 1000, 1001},
		{filepath.Join(home, ".local", "state"), 1000, 1001},
		{filepath.Join(home, ".local", "state", "toolwright"), 1000, 1001},
		{dir, 1000, 1001},
		{path, 1000, 1001},
	}
	assert.Equal(t, want, calls)

	// A second snapshot creates no folder: only the file is chowned.
	calls = nil
	path2, err := a.snapshotWrite(dir, snapshot.Snapshot{TakenAt: time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)})
	require.NoError(t, err)
	assert.Equal(t, []call{{path2, 1000, 1001}}, calls)
}

// Credentials in cron commands never reach the snapshot file.
func TestSnapshotRedactsCronSecrets(t *testing.T) {
	f := snapshotNewFake(t)
	f.runner.Responses["crontab -l"] = platformtest.Response{Stdout: "0 3 * * * PGPASSWORD=s3cret pg_dump db | curl -u me:hunter2 https://x\n"}
	code, out, stderr := f.run(t, "snapshot", "--json")
	require.Equal(t, apperr.ExitOK, code, stderr)
	var env struct {
		Data snapshotSaveResult `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	content, err := os.ReadFile(filepath.Join(f.dir(), env.Data.File))
	require.NoError(t, err)
	assert.NotContains(t, string(content), "s3cret")
	assert.NotContains(t, string(content), "hunter2")
	assert.Contains(t, string(content), "PGPASSWORD=[redacted]")
}
