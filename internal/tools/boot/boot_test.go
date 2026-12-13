package boot

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/platform/platformtest"
	"github.com/shariffcc/toolwright/internal/systemd"
	"github.com/shariffcc/toolwright/internal/testutil"
)

// analyzeRunner answers the three systemd-analyze calls with real output
// captured on image.
func analyzeRunner(t *testing.T, image string) *platformtest.FakeRunner {
	t.Helper()
	fx := func(name string) string { return string(testutil.Fixture(t, "systemd/"+image+"/"+name)) }
	return &platformtest.FakeRunner{
		Installed: map[string]bool{"systemd-analyze": true},
		Responses: map[string]platformtest.Response{
			"systemd-analyze time":                      {Stdout: fx("analyze-time.txt")},
			"systemd-analyze blame --no-pager":          {Stdout: fx("analyze-blame.txt")},
			"systemd-analyze critical-chain --no-pager": {Stdout: fx("analyze-critical-chain.txt")},
		},
	}
}

func TestRunOnRealOutput(t *testing.T) {
	for _, image := range testutil.FixtureImages {
		t.Run(image, func(t *testing.T) {
			c := systemd.Client{Runner: analyzeRunner(t, image), FS: testutil.BootedFS(t)}
			rep, warnings, err := Run(context.Background(), c, Options{Top: 5})
			require.NoError(t, err)
			assert.Empty(t, warnings)
			assert.True(t, rep.Available)
			assert.Zero(t, rep.FirmwareMS, "containers have no firmware phase")
			assert.Positive(t, rep.UserspaceMS)
			assert.Equal(t, rep.UserspaceMS, rep.TotalMS)
			assert.Equal(t, "graphical.target", rep.Target)
			require.Len(t, rep.Slowest, 5)
			assert.GreaterOrEqual(t, rep.Slowest[0].TookMS, rep.Slowest[4].TookMS)
			require.NotEmpty(t, rep.Chain)
			assert.Equal(t, "graphical.target", rep.Chain[0].Unit)
			assert.Equal(t, 0, rep.Chain[0].Depth)
		})
	}
}

func TestRunWithoutSystemdIsAWarning(t *testing.T) {
	c := systemd.Client{Runner: &platformtest.FakeRunner{}, FS: platform.OSFS{Root: t.TempDir()}}
	rep, warnings, err := Run(context.Background(), c, Options{})
	require.NoError(t, err)
	assert.False(t, rep.Available)
	assert.NotNil(t, rep.Slowest, "[] not null in JSON")
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "systemd is not running")
}

func TestRunBeforeBootFinishedIsAWarning(t *testing.T) {
	runner := &platformtest.FakeRunner{
		Installed: map[string]bool{"systemd-analyze": true},
		Responses: map[string]platformtest.Response{"systemd-analyze time": {
			ExitCode: 1, Stderr: "Bootup is not yet finished (org.freedesktop.systemd1.Manager.FinishTimestampMonotonic=0).\n",
		}},
	}
	rep, warnings, err := Run(context.Background(), systemd.Client{Runner: runner, FS: testutil.BootedFS(t)}, Options{})
	require.NoError(t, err)
	assert.False(t, rep.Available)
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "not finished")
}
