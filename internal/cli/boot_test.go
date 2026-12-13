package cli

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/platform/platformtest"
	"github.com/shariffcc/toolwright/internal/testutil"
	"github.com/shariffcc/toolwright/internal/tools/boot"
)

func TestRenderBootGolden(t *testing.T) {
	r, buf := plainRenderer()
	renderBoot(r, boot.Report{
		Available: true, FirmwareMS: 3120, LoaderMS: 1002, KernelMS: 2500, UserspaceMS: 9800, TotalMS: 16422,
		Target: "graphical.target", TargetAtMS: 9700,
		Slowest: []boot.UnitTime{{Unit: "NetworkManager-wait-online.service", TookMS: 6100}, {Unit: "apt-daily.service", TookMS: 840}},
		Chain: []boot.ChainLink{
			{Unit: "graphical.target", AtMS: 9700},
			{Unit: "multi-user.target", Depth: 1, AtMS: 9700},
			{Unit: "docker.service", Depth: 2, AtMS: 7200, TookMS: 2500},
		},
	})
	testutil.Golden(t, "boot_plain", buf.Bytes())
}

// bootFixtureRunner answers systemd-analyze with real Debian 12 output.
func bootFixtureRunner(t *testing.T) *platformtest.FakeRunner {
	t.Helper()
	fx := func(name string) string { return string(testutil.Fixture(t, "systemd/debian-12/"+name)) }
	return &platformtest.FakeRunner{
		Installed: map[string]bool{"systemd-analyze": true},
		Responses: map[string]platformtest.Response{
			"systemd-analyze time":                      {Stdout: fx("analyze-time.txt")},
			"systemd-analyze blame --no-pager":          {Stdout: fx("analyze-blame.txt")},
			"systemd-analyze critical-chain --no-pager": {Stdout: fx("analyze-critical-chain.txt")},
		},
	}
}

func TestBootJSON(t *testing.T) {
	isolate(t)
	code, out, _ := runFake(t, testutil.BootedFS(t), bootFixtureRunner(t), "boot", "--json", "--top", "3")
	require.Equal(t, apperr.ExitOK, code, out)
	var env struct {
		Tool string      `json:"tool"`
		OK   bool        `json:"ok"`
		Data boot.Report `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	assert.Equal(t, "boot", env.Tool)
	assert.True(t, env.OK)
	assert.True(t, env.Data.Available)
	assert.Equal(t, "graphical.target", env.Data.Target)
	assert.Len(t, env.Data.Slowest, 3)
	assert.NotEmpty(t, env.Data.Chain)
}

func TestBootWithoutSystemdWarnsAndExits0(t *testing.T) {
	isolate(t)
	code, out, stderr := runFake(t, platform.OSFS{Root: t.TempDir()}, &platformtest.FakeRunner{}, "boot")
	assert.Equal(t, apperr.ExitOK, code)
	assert.Empty(t, out)
	assert.Contains(t, stderr, "systemd is not running")
}

func TestBootTopMustBePositive(t *testing.T) {
	isolate(t)
	code, _, _ := runFake(t, testutil.BootedFS(t), bootFixtureRunner(t), "boot", "--top", "0")
	assert.Equal(t, apperr.ExitUsage, code)
}
