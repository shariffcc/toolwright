package proc

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/platform"
)

// fakeSystem is a /proc tree whose CPU counters tests can advance.
type fakeSystem struct {
	t    *testing.T
	root string
}

func newFakeSystem(t *testing.T) *fakeSystem {
	t.Helper()
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "proc"), 0o750))
	f := &fakeSystem{t: t, root: root}
	f.write("stat", "cpu 1 2 3\nbtime 1797152262\n")
	f.write("meminfo", "MemTotal:       1000000 kB\n")
	return f
}

func (f *fakeSystem) write(name, content string) {
	f.t.Helper()
	p := filepath.Join(f.root, "proc", name)
	require.NoError(f.t, os.MkdirAll(filepath.Dir(p), 0o750))
	require.NoError(f.t, os.WriteFile(p, []byte(content), 0o600))
}

// proc writes one process: CPU ticks used so far, start ticks, RSS pages.
func (f *fakeSystem) proc(pid, uid int, name, cmdline string, ticks, start uint64, rssPages int) {
	f.t.Helper()
	dir := fmt.Sprint(pid)
	f.write(dir+"/stat", fmt.Sprintf("%d (%s) S 1 %d %d 0 -1 0 0 0 0 0 %d 0 0 0 20 0 1 0 %d 1000 %d", pid, name, pid, pid, ticks, start, rssPages))
	f.write(dir+"/comm", name+"\n")
	f.write(dir+"/cmdline", cmdline)
	f.write(dir+"/status", fmt.Sprintf("Name:\t%s\nUid:\t%d\t%d\t%d\t%d\n", name, uid, uid, uid, uid))
}

func (f *fakeSystem) deps(between func()) Deps {
	return Deps{
		FS:       platform.OSFS{Root: f.root},
		PageSize: 4096,
		LookupUser: func(uid int) string {
			return map[int]string{0: "root", 1000: "you"}[uid]
		},
		Wait: func(context.Context, time.Duration) error { between(); return nil },
	}
}

func TestCPUIsMeasuredOverTheSample(t *testing.T) {
	f := newFakeSystem(t)
	// node has used a lot of CPU in its life but little now; the busy loop
	// the opposite. Sorting by lifetime CPU would get it wrong.
	f.proc(100, 1000, "node", "node\x00server.js\x00", 90000, 500, 50000)
	f.proc(200, 1000, "busy", "sh\x00-c\x00while :; do :; done\x00", 10, 900, 100)
	f.proc(300, 0, "sshd", "/usr/sbin/sshd\x00-D\x00", 5, 10, 2000)
	d := f.deps(func() {
		// 0.5 s sample = 50 ticks per fully busy CPU.
		f.proc(100, 1000, "node", "node\x00server.js\x00", 90005, 500, 50000)          // 10%
		f.proc(200, 1000, "busy", "sh\x00-c\x00while :; do :; done\x00", 60, 900, 100) // 100%
		f.proc(400, 1000, "new", "new\x00", 25, 1200, 10)                              // started during the sample: 50%
		require.NoError(t, os.RemoveAll(filepath.Join(f.root, "proc", "300")))         // sshd ended
	})

	rep, err := Run(context.Background(), d, Options{Sample: 500 * time.Millisecond})
	require.NoError(t, err)
	require.Len(t, rep.Processes, 3, "sshd ended during the sample")
	assert.Equal(t, 3, rep.Matched)
	assert.Equal(t, "cpu", rep.Sort)
	assert.Equal(t, int64(500), rep.SampleMS)

	busy, newer, node := rep.Processes[0], rep.Processes[1], rep.Processes[2]
	assert.Equal(t, "busy", busy.Name)
	assert.InDelta(t, 100, busy.CPUPercent, 0.01)
	assert.Equal(t, "new", newer.Name)
	assert.InDelta(t, 50, newer.CPUPercent, 0.01)
	assert.Equal(t, "node", node.Name)
	assert.InDelta(t, 10, node.CPUPercent, 0.01)
	assert.Equal(t, "you", node.User)
	assert.Equal(t, "node server.js", node.Command)
	assert.Equal(t, int64(50000*4096), node.RSSBytes)
	assert.InDelta(t, 20.0, node.MemPercent, 0.05) // 204.8 MB of 1024 MB
	assert.Equal(t, time.Unix(1797152262+5, 0).UTC(), node.Started)
	assert.Equal(t, "S", node.State)
}

func TestReusedPIDIsANewProcess(t *testing.T) {
	f := newFakeSystem(t)
	f.proc(100, 0, "old", "old\x00", 5000, 100, 1)
	d := f.deps(func() { f.proc(100, 0, "fresh", "fresh\x00", 10, 9999, 1) })
	rep, err := Run(context.Background(), d, Options{})
	require.NoError(t, err)
	require.Len(t, rep.Processes, 1)
	assert.InDelta(t, 20, rep.Processes[0].CPUPercent, 0.01, "10 ticks in 0.5 s, not 10-5000")
}

// The counters of one process only grow; if they went down, the process
// gets 0, not its lifetime total.
func TestCounterGoingDownIsZero(t *testing.T) {
	f := newFakeSystem(t)
	f.proc(100, 0, "odd", "odd\x00", 5000, 100, 1)
	d := f.deps(func() { f.proc(100, 0, "odd", "odd\x00", 4000, 100, 1) })
	rep, err := Run(context.Background(), d, Options{})
	require.NoError(t, err)
	require.Len(t, rep.Processes, 1)
	assert.Zero(t, rep.Processes[0].CPUPercent)
}

// The first reading only needs /proc/<pid>/stat.
func TestFirstSampleReadsOnlyStat(t *testing.T) {
	f := newFakeSystem(t)
	f.proc(100, 1000, "named", "named --flag\x00", 10, 100, 1)
	first, err := snapshot(f.deps(nil), true)
	require.NoError(t, err)
	require.Contains(t, first, 100)
	assert.Equal(t, "named", first[100].Name, "from stat's (name) field")
	assert.Empty(t, first[100].Command, "cmdline not read")
	assert.Equal(t, -1, first[100].UID, "status not read")
	assert.EqualValues(t, 10, first[100].CPUTicks())
}

func TestSortByMemTopAndAll(t *testing.T) {
	f := newFakeSystem(t)
	for i := 1; i <= 20; i++ {
		f.proc(i+1000, 0, fmt.Sprintf("p%02d", i), "", 0, 1, i*100)
	}
	d := f.deps(func() {})
	rep, err := Run(context.Background(), d, Options{Sort: SortMem})
	require.NoError(t, err)
	require.Len(t, rep.Processes, DefaultTop)
	assert.Equal(t, 20, rep.Matched)
	assert.Equal(t, "p20", rep.Processes[0].Name)

	rep, err = Run(context.Background(), d, Options{Sort: SortMem, Top: 3})
	require.NoError(t, err)
	assert.Len(t, rep.Processes, 3)

	rep, err = Run(context.Background(), d, Options{All: true})
	require.NoError(t, err)
	assert.Len(t, rep.Processes, 20)

	_, err = Run(context.Background(), d, Options{Sort: "name"})
	assert.Error(t, err)
}

func TestQueryRanksBestMatchesFirst(t *testing.T) {
	f := newFakeSystem(t)
	f.proc(1, 0, "nginx", "nginx: master process\x00", 0, 1, 1)
	f.proc(2, 0, "nginx-exporter", "/usr/bin/nginx-exporter\x00", 500, 1, 1)
	f.proc(3, 1000, "python3", "python3\x00manage.py\x00--nginx-conf\x00", 900, 1, 1)
	f.proc(4, 1000, "node", "node\x00generate.js\x00", 900, 1, 1) // n…g…i…n…x? no "x": no match
	f.proc(5, 1000, "bash", "bash\x00", 0, 1, 1)
	d := f.deps(func() {})

	rep, err := Run(context.Background(), d, Options{Query: "NGINX"})
	require.NoError(t, err)
	var names []string
	for _, p := range rep.Processes {
		names = append(names, p.Name)
	}
	assert.Equal(t, []string{"nginx", "nginx-exporter", "python3"}, names)

	rep, err = Run(context.Background(), d, Options{Query: "ngx"})
	require.NoError(t, err)
	assert.Len(t, rep.Processes, 3, "subsequence: n…g…x")
}

func TestLeavesOutSelf(t *testing.T) {
	f := newFakeSystem(t)
	f.proc(1, 0, "init", "", 0, 1, 1)
	f.proc(77, 1000, "tw", "tw\x00proc\x00", 0, 1, 1)
	d := f.deps(func() {})
	d.Self = 77
	rep, err := Run(context.Background(), d, Options{})
	require.NoError(t, err)
	require.Len(t, rep.Processes, 1)
	assert.Equal(t, "init", rep.Processes[0].Name)
}

func TestMatchScore(t *testing.T) {
	assert.Equal(t, 4, matchScore("Node", "node", ""))
	assert.Equal(t, 3, matchScore("gin", "nginx", ""))
	assert.Equal(t, 2, matchScore("server.js", "node", "node server.js"))
	assert.Equal(t, 1, matchScore("ngx", "nginx", ""))
	assert.Equal(t, 0, matchScore("xyz", "nginx", "nginx"))
	assert.Equal(t, 1, matchScore("", "anything", ""))
}

// The real /proc, with a real sleep: a busy child shows high CPU.
func TestRealBusyProcess(t *testing.T) {
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("no /proc")
	}
	cmd := exec.CommandContext(t.Context(), "sh", "-c", "while :; do :; done")
	require.NoError(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })

	rep, err := Run(context.Background(), Deps{FS: platform.OSFS{}, PageSize: os.Getpagesize()},
		Options{All: true, Sample: 300 * time.Millisecond})
	require.NoError(t, err)
	for _, p := range rep.Processes {
		if p.PID == cmd.Process.Pid {
			assert.Greater(t, p.CPUPercent, 30.0, "a busy loop uses most of one CPU")
			assert.Equal(t, os.Getuid(), p.UID)
			assert.WithinDuration(t, time.Now(), p.Started, 5*time.Second)
			return
		}
	}
	t.Fatal("busy child not listed")
}
