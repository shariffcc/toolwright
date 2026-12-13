package cli

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/platform/platformtest"
	"github.com/shariffcc/toolwright/internal/systemd"
	"github.com/shariffcc/toolwright/internal/testutil"
	"github.com/shariffcc/toolwright/internal/tools/service"
)

func TestRenderServicesGolden(t *testing.T) {
	r, buf := plainRenderer()
	mem := int64(48 << 20)
	renderServices(r, service.Report{
		Scope: "system", Available: true, Total: 42, Failed: 1, Restarting: 1,
		Units: []service.Unit{
			{Name: "backup.service", Description: "Nightly backup", Active: "failed", Sub: "failed", Result: "exit-code", Problem: service.ProblemFailed},
			{Name: "worker.service", Description: "Queue worker", Active: "activating", Sub: "auto-restart", Restarts: 7, MemoryBytes: &mem, Problem: service.ProblemRestarting},
		},
	})
	r.Blank()
	renderServiceDetail(r, service.Detail{
		Scope: "system",
		Unit: service.Unit{
			Name: "backup.service", Description: "Nightly backup", Active: "failed", Sub: "failed",
			Result: "exit-code", Since: time.Date(2026, 12, 13, 3, 0, 5, 0, time.UTC), Problem: service.ProblemFailed,
		},
		Logs: []systemd.Entry{
			{Time: time.Date(2026, 12, 13, 3, 0, 4, 0, time.UTC), Priority: 6, Message: "Starting backup..."},
			{Time: time.Date(2026, 12, 13, 3, 0, 5, 0, time.UTC), Priority: 3, Message: "rsync: connection refused"},
		},
	})
	testutil.Golden(t, "service_plain", buf.Bytes())
}

func TestRenderServicesAllFine(t *testing.T) {
	var out, errOut bytes.Buffer
	r := output.New(output.Options{Mode: output.ModePlain, Stdout: &out, Stderr: &errOut})
	renderServices(r, service.Report{Scope: "user", Available: true, Total: 3, Units: []service.Unit{}})
	assert.Contains(t, out.String()+errOut.String(), "all 3 user services are fine")
}

const twfailShow = "systemctl --no-pager show -p Id,Description,LoadState,ActiveState,SubState,Result,NRestarts,MainPID,MemoryCurrent,StateChangeTimestamp -- twfail.service"

// serviceFixtureRunner answers systemctl and journalctl with real Debian 12
// output for a unit that always fails.
func serviceFixtureRunner(t *testing.T) *platformtest.FakeRunner {
	t.Helper()
	fx := func(name string) string { return string(testutil.Fixture(t, "systemd/debian-12/"+name)) }
	return &platformtest.FakeRunner{
		Installed: map[string]bool{"systemctl": true, "journalctl": true},
		Responses: map[string]platformtest.Response{
			"systemctl --no-pager list-units --output=json --type=service --all": {Stdout: fx("list-units-failed-json.json")},
			twfailShow: {Stdout: fx("show-twfail.txt")},
			// Asked only when this test's user can read the system journal.
			"journalctl --no-pager --quiet --output=json --unit=twfail.service --lines=10": {Stdout: fx("journal-twfail-json.json")},
		},
	}
}

func TestServiceListJSONFailedExits3(t *testing.T) {
	isolate(t)
	code, out, _ := runFake(t, testutil.BootedFS(t), serviceFixtureRunner(t), "service", "--json")
	assert.Equal(t, apperr.ExitCheckFailed, code)
	// The report is still there, and the envelope says the check failed.
	var env struct {
		Tool  string         `json:"tool"`
		OK    bool           `json:"ok"`
		Data  service.Report `json:"data"`
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	assert.Equal(t, "service", env.Tool)
	assert.False(t, env.OK)
	assert.Equal(t, "check_failed", env.Error.Code)
	assert.True(t, env.Data.Available)
	assert.Equal(t, 1, env.Data.Failed)
	require.Len(t, env.Data.Units, 1)
	assert.Equal(t, "twfail.service", env.Data.Units[0].Name)
	assert.Nil(t, env.Data.Units[0].MemoryBytes, "[not set] is null, not 0")
}

func TestServiceShowFailedExits3(t *testing.T) {
	isolate(t)
	code, out, _ := runFake(t, testutil.BootedFS(t), serviceFixtureRunner(t), "service", "twfail.service", "--json")
	assert.Equal(t, apperr.ExitCheckFailed, code)
	var env struct {
		OK    bool           `json:"ok"`
		Data  service.Detail `json:"data"`
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	assert.False(t, env.OK)
	assert.Equal(t, "check_failed", env.Error.Code)
	assert.Equal(t, service.ProblemFailed, env.Data.Unit.Problem)
	assert.Equal(t, "exit-code", env.Data.Unit.Result)
	assert.NotNil(t, env.Data.Logs, "logs is [] when unreadable, never null")
}

func TestServiceShowMissingIsNotFound(t *testing.T) {
	isolate(t)
	runner := &platformtest.FakeRunner{
		Installed: map[string]bool{"systemctl": true},
		Responses: map[string]platformtest.Response{
			"systemctl --no-pager show -p Id,Description,LoadState,ActiveState,SubState,Result,NRestarts,MainPID,MemoryCurrent,StateChangeTimestamp -- nope.service": {
				Stdout: "Id=nope.service\nLoadState=not-found\nActiveState=inactive\n",
			},
		},
	}
	code, _, stderr := runFake(t, testutil.BootedFS(t), runner, "service", "nope.service")
	assert.Equal(t, apperr.ExitError, code)
	assert.Contains(t, stderr, "no such service: nope.service")
}

func TestServiceWithoutSystemdWarnsAndExits0(t *testing.T) {
	isolate(t)
	for _, args := range [][]string{{"service"}, {"service", "cron.service"}} {
		code, out, stderr := runFake(t, platform.OSFS{Root: t.TempDir()}, &platformtest.FakeRunner{}, args...)
		assert.Equal(t, apperr.ExitOK, code, args)
		assert.Empty(t, out, args)
		assert.Contains(t, stderr, "systemd is not running", args)
	}
}

func TestServiceUsageErrors(t *testing.T) {
	isolate(t)
	for _, args := range [][]string{
		{"service", "a.service", "b.service"},
		{"service", "--all", "cron.service"},
		{"service", "../etc/passwd"},
		{"service", "ssh*"}, // systemctl show would expand it
	} {
		code, _, _ := runFake(t, testutil.BootedFS(t), serviceFixtureRunner(t), args...)
		assert.Equal(t, apperr.ExitUsage, code, args)
	}
}

func TestUserScope(t *testing.T) {
	s, err := userScope(platform.Identity{UID: 1000}, false)
	require.NoError(t, err)
	assert.Equal(t, systemd.Scope{}, s)

	s, err = userScope(platform.Identity{UID: 1000}, true)
	require.NoError(t, err)
	assert.Equal(t, systemd.Scope{User: true}, s)

	// Under sudo, --user means the invoking user's manager.
	s, err = userScope(platform.Identity{IsRoot: true, SudoUser: "alice"}, true)
	require.NoError(t, err)
	assert.Equal(t, systemd.Scope{User: true, Machine: "alice@.host"}, s)

	_, err = userScope(platform.Identity{IsRoot: true}, true)
	assert.Equal(t, apperr.CodeUsage, apperr.CodeOf(err))
}
