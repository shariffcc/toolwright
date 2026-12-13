package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/platform/platformtest"
	"github.com/shariffcc/toolwright/internal/testutil"
	"github.com/shariffcc/toolwright/internal/tools/updates"
)

func TestRenderUpdatesGolden(t *testing.T) {
	now := time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)
	r, buf := plainRenderer()
	renderUpdates(r, updates.Report{
		Available: true, ListsUpdated: now.Add(-3 * time.Hour), Security: 1,
		Upgrades: []updates.Package{
			{Name: "tar", Current: "1.35+dfsg-3ubuntu0.4", Version: "1.35+dfsg-3ubuntu0.5", Arch: "amd64",
				Origins: []string{"Ubuntu:24.04/noble-security"}, Security: true},
			{Name: "curl", Current: "8.5.0-2ubuntu10.5", Version: "8.5.0-2ubuntu10.6", Arch: "amd64",
				Origins: []string{"Ubuntu:24.04/noble-updates"}},
			{Name: "linux-image-6.8.0-50-generic", Version: "6.8.0-50.51", Arch: "amd64",
				Origins: []string{"Ubuntu:24.04/noble-updates"}},
		},
		Held: []string{"docker-ce"}, Phased: []string{"mutter"},
		RebootRequired: true, RebootPackages: []string{"linux-base"},
	}, now)
	testutil.Golden(t, "updates_plain", buf.Bytes())
}

// updatesRoot is a filesystem whose apt lists were updated an hour ago.
func updatesRoot(t *testing.T) platform.OSFS {
	t.Helper()
	root := t.TempDir()
	partial := filepath.Join(root, "var/lib/apt/lists/partial")
	require.NoError(t, os.MkdirAll(partial, 0o755))
	hourAgo := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(partial, hourAgo, hourAgo))
	return platform.OSFS{Root: root}
}

func aptRunner(t *testing.T, sim string) *platformtest.FakeRunner {
	t.Helper()
	return &platformtest.FakeRunner{
		Installed: map[string]bool{"apt-get": true, "apt-mark": true},
		Responses: map[string]platformtest.Response{
			"apt-get -s dist-upgrade": {Stdout: sim},
			"apt-mark showhold":       {Stdout: ""},
		},
	}
}

func TestUpdatesSecurityExits3(t *testing.T) {
	isolate(t)
	sim := string(testutil.Fixture(t, "apt/ubuntu-24.04/dist-upgrade-sim.txt"))
	code, out, _ := runFake(t, updatesRoot(t), aptRunner(t, sim), "updates", "--json")
	assert.Equal(t, apperr.ExitCheckFailed, code)
	var env struct {
		Tool  string         `json:"tool"`
		OK    bool           `json:"ok"`
		Data  updates.Report `json:"data"`
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	assert.Equal(t, "updates", env.Tool)
	assert.False(t, env.OK)
	assert.Equal(t, "check_failed", env.Error.Code)
	assert.Equal(t, 8, env.Data.Security)
	assert.Len(t, env.Data.Upgrades, 9)
	assert.True(t, env.Data.Upgrades[0].Security, "security first")
	assert.False(t, env.Data.ListsStale)
}

func TestUpdatesNothingPendingExits0(t *testing.T) {
	isolate(t)
	code, _, stderr := runFake(t, updatesRoot(t), aptRunner(t, "0 upgraded, 0 newly installed, 0 to remove and 0 not upgraded.\n"), "updates")
	assert.Equal(t, apperr.ExitOK, code, stderr)
	assert.Contains(t, stderr, "no updates pending")
}

func TestUpdatesWithoutAptWarnsAndExits0(t *testing.T) {
	isolate(t)
	code, out, stderr := runFake(t, updatesRoot(t), &platformtest.FakeRunner{}, "updates")
	assert.Equal(t, apperr.ExitOK, code)
	assert.Empty(t, out)
	assert.Contains(t, stderr, "apt-get is not installed")
}

func TestUpdatesExitReasons(t *testing.T) {
	assert.NoError(t, updatesCheckErr(updates.Report{}))
	err := updatesCheckErr(updates.Report{Security: 2, RebootRequired: true})
	assert.Equal(t, apperr.CodeCheckFailed, apperr.CodeOf(err))
	assert.EqualError(t, err, "2 security update(s) pending, a reboot is required")
}
