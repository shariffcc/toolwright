package ports

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/dockerx"
	"github.com/shariffcc/toolwright/internal/platform"
)

// /proc/net header line; the parser skips it.
const netHeader = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"

// netLine builds one /proc/net/{tcp,udp} line. Only the fields the parser
// reads matter: local, remote, state, uid and inode.
func netLine(local, remote, state string, uid int, inode uint64) string {
	return fmt.Sprintf("   0: %s %s %s 00000000:00000000 00:00000000 00000000 %5d        0 %d 1 0000000000000000 100 0 0 10 0\n",
		local, remote, state, uid, inode)
}

// fakeProc is a fake /proc tree inside a temp dir, read through
// platform.OSFS{Root: dir}. Socket fds are real (dangling) symlinks whose
// target is "socket:[inode]", exactly like the kernel's.
type fakeProc struct {
	t    *testing.T
	root string
}

func newFakeProc(t *testing.T) *fakeProc {
	t.Helper()
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "proc", "net"), 0o755))
	return &fakeProc{t: t, root: root}
}

func (f *fakeProc) fs() platform.FS { return platform.OSFS{Root: f.root} }

func (f *fakeProc) write(rel, content string) {
	f.t.Helper()
	p := filepath.Join(f.root, rel)
	require.NoError(f.t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(f.t, os.WriteFile(p, []byte(content), 0o644))
}

func (f *fakeProc) net(file string, lines ...string) {
	f.write("proc/net/"+file, netHeader+strings.Join(lines, ""))
}

// process creates /proc/<pid> with stat, comm, cmdline and one fd per inode.
func (f *fakeProc) process(pid, ppid int, name string, start uint64, inodes ...uint64) {
	f.t.Helper()
	dir := "proc/" + strconv.Itoa(pid)
	// Fields after ")": state ppid pgrp session tty tpgid flags minflt
	// cminflt majflt cmajflt utime stime cutime cstime priority nice
	// num_threads itrealvalue starttime ...
	f.write(dir+"/stat", fmt.Sprintf("%d (%s) S %d 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 %d 0 0\n", pid, name, ppid, start))
	f.write(dir+"/comm", name+"\n")
	f.write(dir+"/cmdline", "/usr/bin/"+name+"\x00--flag\x00")
	fdDir := filepath.Join(f.root, dir, "fd")
	require.NoError(f.t, os.MkdirAll(fdDir, 0o755))
	for i, ino := range inodes {
		require.NoError(f.t, os.Symlink(fmt.Sprintf("socket:[%d]", ino), filepath.Join(fdDir, strconv.Itoa(3+i))))
	}
}

func (f *fakeProc) exit(pid int) {
	require.NoError(f.t, os.RemoveAll(filepath.Join(f.root, "proc", strconv.Itoa(pid))))
}

// standard sets up: nginx (pid 100) on tcp :80 and tcp6 :80, postgres (pid
// 200) on 127.0.0.1:5432 with one established client, dnsmasq (pid 300) on
// udp :53, and a socket on :8080 that only docker-proxy (not visible) holds.
func (f *fakeProc) standard() {
	f.net("tcp",
		netLine("00000000:0050", "00000000:0000", "0A", 0, 1001),   // 0.0.0.0:80 LISTEN
		netLine("0100007F:1538", "00000000:0000", "0A", 113, 2001), // 127.0.0.1:5432 LISTEN
		netLine("0100007F:1538", "0100007F:D431", "01", 113, 2002), // established
		netLine("00000000:1F90", "00000000:0000", "0A", 0, 4001),   // 0.0.0.0:8080 LISTEN
	)
	f.net("tcp6",
		netLine("00000000000000000000000000000000:0050", "00000000000000000000000000000000:0000", "0A", 0, 1002), // [::]:80
	)
	f.net("udp",
		netLine("00000000:0035", "00000000:0000", "07", 0, 3001), // 0.0.0.0:53
	)
	f.process(100, 1, "nginx", 5000, 1001, 1002)
	f.process(200, 1, "postgres", 6000, 2001, 2002)
	f.process(300, 1, "dnsmasq", 7000, 3001)
}

type fakeDocker struct{ pubs []dockerx.PublishedPort }

func (d fakeDocker) PublishedPorts(context.Context) ([]dockerx.PublishedPort, error) {
	return d.pubs, nil
}

func names(uid int) string { return map[int]string{0: "root", 113: "postgres"}[uid] }

func TestParseHexAddrPort(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{"0100007F:0CEA", "127.0.0.1:3306"},
		{"00000000:0050", "0.0.0.0:80"},
		{"00000000000000000000000001000000:1F90", "[::1]:8080"},
		{"00000000000000000000000000000000:0050", "[::]:80"},
		// IPv4-mapped IPv6 (::ffff:127.0.0.1) is shown as plain IPv4.
		{"0000000000000000FFFF00000100007F:0016", "127.0.0.1:22"},
	}
	for _, tt := range tests {
		got, err := parseHexAddrPort(tt.in)
		require.NoError(t, err, tt.in)
		assert.Equal(t, tt.want, got.String(), tt.in)
	}

	for _, bad := range []string{"0100007F", "XYZ:0050", "0100:0050", "0100007F:FFFFF"} {
		_, err := parseHexAddrPort(bad)
		assert.Error(t, err, bad)
	}
}

func TestParseProcNetStates(t *testing.T) {
	data := netHeader +
		netLine("00000000:0050", "00000000:0000", "0A", 0, 1) +
		netLine("0100007F:1538", "0100007F:D431", "01", 0, 2) +
		"short line\n"
	tcp, err := parseProcNet("tcp", []byte(data))
	require.NoError(t, err)
	require.Len(t, tcp, 2, "malformed lines are skipped")
	assert.Equal(t, "LISTEN", tcp[0].state)
	assert.Equal(t, "ESTABLISHED", tcp[1].state)

	udp, err := parseProcNet("udp", []byte(netHeader+netLine("00000000:0035", "00000000:0000", "07", 0, 3)))
	require.NoError(t, err)
	assert.Equal(t, "UNCONN", udp[0].state, "a bound udp socket is the udp 'listener'")
}

func TestListListeningSockets(t *testing.T) {
	p := newFakeProc(t)
	p.standard()
	deps := Deps{
		FS:         p.fs(),
		LookupUser: names,
		Docker:     fakeDocker{pubs: []dockerx.PublishedPort{{Container: "web", Proto: "tcp", PublicPort: 8080}}},
	}

	res, warnings, err := List(context.Background(), deps, Options{})
	require.NoError(t, err)
	assert.Empty(t, warnings)

	var rows []string
	for _, s := range res.Sockets {
		rows = append(rows, fmt.Sprintf("%s %s:%d %s pid=%d %s user=%s container=%s",
			s.Proto, s.Address, s.Port, s.State, s.PID, s.Process, s.User, s.Container))
	}
	// Sorted by port, then protocol; established connection hidden.
	assert.Equal(t, []string{
		"udp 0.0.0.0:53 UNCONN pid=300 dnsmasq user=root container=",
		"tcp 0.0.0.0:80 LISTEN pid=100 nginx user=root container=",
		"tcp6 :::80 LISTEN pid=100 nginx user=root container=",
		"tcp 127.0.0.1:5432 LISTEN pid=200 postgres user=postgres container=",
		"tcp 0.0.0.0:8080 LISTEN pid=0  user=root container=web",
	}, rows)
	assert.Equal(t, "/usr/bin/nginx --flag", res.Sockets[1].Command)
}

func TestListAllAndPortFilter(t *testing.T) {
	p := newFakeProc(t)
	p.standard()
	deps := Deps{FS: p.fs()}

	res, _, err := List(context.Background(), deps, Options{All: true, Port: 5432})
	require.NoError(t, err)
	require.Len(t, res.Sockets, 2)
	est := res.Sockets[0]
	if est.State != "ESTABLISHED" {
		est = res.Sockets[1]
	}
	assert.Equal(t, "ESTABLISHED", est.State)
	assert.Equal(t, "127.0.0.1", est.RemoteAddress)
	assert.Equal(t, 54321, est.RemotePort)
	assert.Equal(t, "113", est.User, "without LookupUser the uid is shown")

	res, _, err = List(context.Background(), deps, Options{Port: 9999})
	require.NoError(t, err)
	assert.Empty(t, res.Sockets)
}

func TestListWarnsAboutHiddenProcesses(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read every fd directory")
	}
	p := newFakeProc(t)
	p.net("tcp", netLine("00000000:0016", "00000000:0000", "0A", 0, 9001))
	p.process(400, 1, "sshd", 100) // owns the socket, but we can't look inside
	fdDir := filepath.Join(p.root, "proc", "400", "fd")
	require.NoError(t, os.Chmod(fdDir, 0))
	t.Cleanup(func() { _ = os.Chmod(fdDir, 0o755) })

	res, warnings, err := List(context.Background(), Deps{FS: p.fs()}, Options{})
	require.NoError(t, err)
	require.Len(t, res.Sockets, 1)
	assert.Zero(t, res.Sockets[0].PID)
	assert.Equal(t, 1, res.HiddenProcesses)
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "sudo")
}

// fakeKiller records signals instead of sending them; onSignal lets a test
// simulate the process reacting (e.g. exiting).
type fakeKiller struct {
	mu       sync.Mutex
	sent     []string
	onSignal func(pid int)
}

func (k *fakeKiller) Signal(pid int, sig syscall.Signal) error {
	k.mu.Lock()
	k.sent = append(k.sent, fmt.Sprintf("%d %s", pid, sig))
	k.mu.Unlock()
	if k.onSignal != nil {
		k.onSignal(pid)
	}
	return nil
}

func (k *fakeKiller) signals() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]string(nil), k.sent...)
}

func killDeps(p *fakeProc, k *fakeKiller) KillDeps {
	return KillDeps{Deps: Deps{FS: p.fs(), LookupUser: names}, Killer: k, WaitTimeout: 300 * time.Millisecond}
}

func TestPlanKillDedupesOneProcessOnTwoSockets(t *testing.T) {
	p := newFakeProc(t)
	p.standard()
	k := &fakeKiller{}

	plan, _, err := PlanKill(context.Background(), killDeps(p, k), KillOptions{Port: 80})
	require.NoError(t, err)
	require.NoError(t, plan.Validate())
	require.Len(t, plan.Actions, 1, "nginx listens on tcp and tcp6 but is one action")
	a := plan.Actions[0]
	assert.Equal(t, "ports.kill.pid-100", a.ID)
	assert.Equal(t, confirm.KindKill, a.Kind)
	assert.Empty(t, a.Blocked)
	assert.Contains(t, a.Description, "SIGTERM")
	assert.Empty(t, k.signals(), "planning never signals")
}

func TestPlanKillBlocksUnsafeTargets(t *testing.T) {
	p := newFakeProc(t)
	p.net("tcp",
		netLine("00000000:0001", "00000000:0000", "0A", 0, 11), // init
		netLine("00000000:0002", "00000000:0000", "0A", 0, 12), // kernel thread
		netLine("00000000:0003", "00000000:0000", "0A", 0, 13), // tw itself
		netLine("00000000:0004", "00000000:0000", "0A", 0, 14), // unknown owner
		netLine("00000000:0005", "00000000:0000", "0A", 0, 15), // docker
	)
	p.process(1, 0, "systemd", 1, 11)
	p.process(50, 2, "kworker", 2, 12)
	p.process(777, 1, "tw", 3, 13)
	docker := fakeDocker{pubs: []dockerx.PublishedPort{{Container: "db", Proto: "tcp", PublicPort: 5}}}

	tests := []struct {
		port    int
		blocked string
	}{
		{1, "PID 1"},
		{2, "kernel thread"},
		{3, "tw itself"},
		{4, "sudo"},
		{5, "docker stop db"},
	}
	for _, tt := range tests {
		k := &fakeKiller{}
		d := killDeps(p, k)
		d.Docker = docker
		plan, _, err := PlanKill(context.Background(), d, KillOptions{Port: tt.port, SelfPID: 777})
		require.NoError(t, err, "port %d", tt.port)
		require.Len(t, plan.Actions, 1)
		assert.Contains(t, plan.Actions[0].Blocked, tt.blocked, "port %d", tt.port)
		assert.Empty(t, plan.Runnable())
	}
}

func TestPlanKillNothingListening(t *testing.T) {
	p := newFakeProc(t)
	p.standard()
	_, _, err := PlanKill(context.Background(), killDeps(p, &fakeKiller{}), KillOptions{Port: 9999})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "nothing is listening on port 9999")
	assert.Equal(t, apperr.CodeNotFound, apperr.CodeOf(err))
	assert.Equal(t, apperr.ExitError, apperr.ExitCode(err), "still exit 1")
}

func TestKillExecutorSignalsAndWaits(t *testing.T) {
	p := newFakeProc(t)
	p.standard()
	k := &fakeKiller{onSignal: p.exit} // the process exits when signalled

	plan, run, err := PlanKill(context.Background(), killDeps(p, k), KillOptions{Port: 5432, Force: true})
	require.NoError(t, err)
	results := confirm.Execute(context.Background(), plan.Runnable(), run, nil)
	require.Len(t, results, 1)
	assert.Equal(t, confirm.StatusDone, results[0].Status, results[0].Error)
	assert.Equal(t, []string{"200 killed"}, k.signals())
}

func TestKillExecutorReportsSurvivor(t *testing.T) {
	p := newFakeProc(t)
	p.standard()
	k := &fakeKiller{} // the process ignores SIGTERM

	plan, run, err := PlanKill(context.Background(), killDeps(p, k), KillOptions{Port: 53})
	require.NoError(t, err)
	results := confirm.Execute(context.Background(), plan.Runnable(), run, nil)
	require.Len(t, results, 1)
	assert.Equal(t, confirm.StatusFailed, results[0].Status)
	assert.Contains(t, results[0].Error, "--force")
	assert.Equal(t, []string{"300 terminated"}, k.signals())
}

func TestKillExecutorGuardsAgainstPIDReuse(t *testing.T) {
	p := newFakeProc(t)
	p.standard()
	k := &fakeKiller{}

	plan, run, err := PlanKill(context.Background(), killDeps(p, k), KillOptions{Port: 5432})
	require.NoError(t, err)

	// Between planning and confirming, postgres exits and its PID is reused
	// by an unrelated process (different start time).
	p.exit(200)
	p.process(200, 1, "innocent", 99999)

	results := confirm.Execute(context.Background(), plan.Runnable(), run, nil)
	assert.Equal(t, confirm.StatusFailed, results[0].Status)
	assert.Contains(t, results[0].Error, "different process")
	assert.Empty(t, k.signals(), "the new process must not be signalled")
}

func TestKillExecutorProcessAlreadyGone(t *testing.T) {
	p := newFakeProc(t)
	p.standard()
	k := &fakeKiller{}

	plan, run, err := PlanKill(context.Background(), killDeps(p, k), KillOptions{Port: 5432})
	require.NoError(t, err)
	p.exit(200)

	results := confirm.Execute(context.Background(), plan.Runnable(), run, nil)
	assert.Equal(t, confirm.StatusDone, results[0].Status, "the goal (port free) is reached")
	assert.Empty(t, k.signals())
}

// TestKillDryRunChangesNothing is the safety test required for every
// destructive command: with --dry-run the plan is built and shown, and no
// signal is ever sent.
func TestKillDryRunChangesNothing(t *testing.T) {
	p := newFakeProc(t)
	p.standard()
	k := &fakeKiller{onSignal: p.exit}

	plan, run, err := PlanKill(context.Background(), killDeps(p, k), KillOptions{Port: 80, Force: true})
	require.NoError(t, err)
	decision, chosen, err := confirm.Decide(context.Background(), plan, confirm.Options{DryRun: true, Yes: true})
	require.NoError(t, err)
	assert.Equal(t, confirm.DryRun, decision)
	assert.Empty(t, chosen)
	_ = run // never called on the dry-run path

	assert.Empty(t, k.signals())
	_, err = os.Stat(filepath.Join(p.root, "proc", "100"))
	assert.NoError(t, err, "nginx is still running")
}
