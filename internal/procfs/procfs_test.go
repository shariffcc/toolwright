package procfs

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/platform"
)

// fakeProc writes files under root/proc/<pid>/.
func fakeProc(t *testing.T, root string, pid string, files map[string]string) {
	t.Helper()
	dir := filepath.Join(root, "proc", pid)
	require.NoError(t, os.MkdirAll(dir, 0o750))
	for name, content := range files {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
	}
}

func TestReadFakeProcess(t *testing.T) {
	root := t.TempDir()
	// A name with spaces and parentheses: the fields start after the last ")".
	stat := "4242 (my (odd) name) S 1 4242 4242 0 -1 4194560 100 0 0 0 250 50 0 0 20 0 1 0 123456 1000000 2048 18446744073709551615 0 0 0 0 0 0 0 0 0 0 0 0 17 3 0 0 0 0 0"
	fakeProc(t, root, "4242", map[string]string{
		"stat":    stat,
		"comm":    "my (odd) name\n",
		"cmdline": "node\x00server.js\x00--port\x003000\x00",
		"status":  "Name:\tnode\nUid:\t1000\t1000\t1000\t1000\nGid:\t1000\t1000\t1000\t1000\n",
	})
	fakeProc(t, root, "self", nil) // not numeric: skipped by PIDs
	fsys := platform.OSFS{Root: root}

	pids, err := PIDs(fsys)
	require.NoError(t, err)
	assert.Equal(t, []int{4242}, pids)

	p, err := Read(fsys, 4242)
	require.NoError(t, err)
	assert.Equal(t, Proc{
		PID: 4242, PPID: 1, Name: "my (odd) name", Command: "node server.js --port 3000", State: 'S',
		UTime: 250, STime: 50, StartTicks: 123456, RSSPages: 2048, UID: 1000,
	}, p)
	assert.Equal(t, uint64(300), p.CPUTicks())

	_, err = Read(fsys, 1)
	assert.Error(t, err, "gone")
}

func TestKernelThread(t *testing.T) {
	assert.True(t, Proc{PID: 2}.IsKernelThread())
	assert.True(t, Proc{PID: 77, PPID: 2}.IsKernelThread())
	assert.False(t, Proc{PID: 77, PPID: 1}.IsKernelThread())
}

func TestBootTimeAndMemTotalFake(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "proc"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(root, "proc", "stat"), []byte("cpu  1 2 3\nbtime 1797152262\nprocesses 9\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "proc", "meminfo"), []byte("MemTotal:       16303384 kB\nMemFree: 1 kB\n"), 0o600))
	fsys := platform.OSFS{Root: root}

	bt, err := BootTime(fsys)
	require.NoError(t, err)
	assert.Equal(t, time.Unix(1797152262, 0), bt)
	assert.Equal(t, bt.Add(1234*time.Second+500*time.Millisecond), StartTime(bt, 123450))

	mem, err := MemTotal(fsys)
	require.NoError(t, err)
	assert.Equal(t, int64(16303384*1024), mem)
}

// The real /proc: a child started now must have a start time of about now,
// which checks btime, the stat field and TicksPerSecond together.
func TestRealChildStartTime(t *testing.T) {
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("no /proc")
	}
	before := time.Now()
	cmd := exec.CommandContext(t.Context(), "sleep", "5")
	require.NoError(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })

	fsys := platform.OSFS{}
	p, err := Read(fsys, cmd.Process.Pid)
	require.NoError(t, err)
	assert.Equal(t, os.Getuid(), p.UID)
	assert.Equal(t, os.Getpid(), p.PPID)
	bt, err := BootTime(fsys)
	require.NoError(t, err)
	// btime is whole seconds and ticks are 10 ms: allow a little slack.
	assert.WithinDuration(t, before, StartTime(bt, p.StartTicks), 2*time.Second)

	mem, err := MemTotal(fsys)
	require.NoError(t, err)
	assert.Positive(t, mem)
}

func TestCutCommandKeepsUTF8Valid(t *testing.T) {
	assert.Equal(t, "short", CutCommand("short", 10))
	assert.Equal(t, "abcdefghij…", CutCommand("abcdefghijk", 10))
	// "é" is two bytes; a cut at byte 10 would split it.
	got := CutCommand("abcdefghié-and-more", 10)
	assert.Equal(t, "abcdefghi…", got)
	assert.True(t, utf8.ValidString(got))
}
