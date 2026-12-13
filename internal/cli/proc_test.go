package cli

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/testutil"
	"github.com/shariffcc/toolwright/internal/tools/proc"
)

func TestRenderProcGolden(t *testing.T) {
	r, buf := plainRenderer()
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	renderProc(r, proc.Report{Sort: "cpu", SampleMS: 500, Matched: 40, Processes: []proc.Process{
		{PID: 4242, User: "you", Name: "node", Command: "node /home/you/projects/api/node_modules/.bin/next dev --port 3000 --hostname 0.0.0.0",
			CPUPercent: 187.4, RSSBytes: 812 << 20, MemPercent: 5.1, Started: now.Add(-3 * time.Hour)},
		{PID: 911, User: "postgres", Name: "postgres", Command: "postgres: checkpointer", CPUPercent: 2.0, RSSBytes: 64 << 20, MemPercent: 0.4, Started: now.Add(-50 * time.Hour)},
		{PID: 77, User: "root", Name: "kswapd0", CPUPercent: 0.5, Started: now.Add(-50 * time.Hour)},
	}}, now)
	testutil.Golden(t, "proc_plain", buf.Bytes())
}

// The real system: a sleeping child found by its unique command line.
func TestProcJSONFindsChild(t *testing.T) {
	isolate(t)
	marker := "tw-proc-test-" + strconv.Itoa(os.Getpid())
	// Two commands, so the shell stays (and keeps the marker in its command
	// line) instead of exec-ing sleep as newer dash does for a single one.
	cmd := exec.CommandContext(t.Context(), "sh", "-c", "sleep 30; true # "+marker)
	require.NoError(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })

	code, out, _ := run(t, "proc", marker, "--json", "--sort", "mem")
	require.Equal(t, apperr.ExitOK, code, out)
	var env struct {
		Tool string      `json:"tool"`
		Data proc.Report `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	assert.Equal(t, "proc", env.Tool)
	assert.Equal(t, "mem", env.Data.Sort)
	require.NotEmpty(t, env.Data.Processes)
	assert.Equal(t, cmd.Process.Pid, env.Data.Processes[0].PID)
}

func TestProcUsageErrors(t *testing.T) {
	isolate(t)
	for _, args := range [][]string{
		{"proc", "--sort", "name"},
		{"proc", "--top", "0"},
		{"proc", "a", "b"},
	} {
		code, _, _ := run(t, args...)
		assert.Equal(t, apperr.ExitUsage, code, args)
	}
}

// `tw proc kill` will be a subcommand; `tw proc -- kill` must still search
// for processes named "kill". A stand-in subcommand shows how cobra routes
// both once it exists.
func TestProcDashDashKillIsAQuery(t *testing.T) {
	isolate(t)
	for _, tt := range []struct {
		args      []string
		wantKill  bool
		wantQuery []string
	}{
		{[]string{"proc", "kill"}, true, nil},
		{[]string{"proc", "--", "kill"}, false, []string{"kill"}},
	} {
		a := &app{
			stdin: strings.NewReader(""), stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{},
			tool: "tw", log: slog.New(slog.DiscardHandler), fs: platform.OSFS{}, runner: platform.ExecRunner{}, getenv: os.Getenv,
		}
		root := newRootCmd(a)
		procCmd, _, err := root.Find([]string{"proc"})
		require.NoError(t, err)
		var gotKill bool
		var gotQuery []string
		procCmd.RunE = func(_ *cobra.Command, args []string) error { gotQuery = args; return nil }
		procCmd.AddCommand(&cobra.Command{Use: "kill", RunE: func(*cobra.Command, []string) error { gotKill = true; return nil }})
		root.SetArgs(tt.args)
		require.NoError(t, root.Execute(), tt.args)
		assert.Equal(t, tt.wantKill, gotKill, tt.args)
		assert.Equal(t, tt.wantQuery, gotQuery, tt.args)
	}
}
