package updates

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/platform/platformtest"
	"github.com/shariffcc/toolwright/internal/testutil"
)

var now = time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)

func fixtureRunner(t *testing.T, image string) *platformtest.FakeRunner {
	t.Helper()
	fx := func(name string) string { return string(testutil.Fixture(t, "apt/"+image+"/"+name)) }
	return &platformtest.FakeRunner{
		Installed: map[string]bool{"apt-get": true, "apt-mark": true},
		Responses: map[string]platformtest.Response{
			"apt-get -s dist-upgrade": {Stdout: fx("dist-upgrade-sim.txt")},
			"apt-mark showhold":       {Stdout: fx("showhold.txt")},
		},
	}
}

// root builds a fake filesystem; files maps paths to mtimes (zero: now).
// A path ending in "/" is a directory.
func root(t *testing.T, files map[string]time.Time) string {
	t.Helper()
	dir := t.TempDir()
	for name, mtime := range files {
		p := filepath.Join(dir, name)
		if strings.HasSuffix(name, "/") {
			require.NoError(t, os.MkdirAll(p, 0o755))
		} else {
			require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
			require.NoError(t, os.WriteFile(p, nil, 0o644))
		}
		if !mtime.IsZero() {
			require.NoError(t, os.Chtimes(p, mtime, mtime))
		}
	}
	return dir
}

func TestRunOnRealOutput(t *testing.T) {
	cases := map[string]struct{ upgrades, security int }{
		"debian-12":    {8, 8},
		"ubuntu-22.04": {19, 19},
		"ubuntu-24.04": {9, 8},
	}
	for image, want := range cases {
		t.Run(image, func(t *testing.T) {
			fsys := platform.OSFS{Root: root(t, map[string]time.Time{listsPartial + "/": now.Add(-2 * time.Hour)})}
			rep, warnings, err := Run(context.Background(), Deps{FS: fsys, Runner: fixtureRunner(t, image), Now: now})
			require.NoError(t, err)
			assert.Empty(t, warnings)
			assert.True(t, rep.Available)
			assert.False(t, rep.ListsStale)
			assert.Len(t, rep.Upgrades, want.upgrades)
			assert.Equal(t, want.security, rep.Security)
			assert.Equal(t, []string{"cron"}, rep.Held)
			assert.True(t, rep.NeedsAttention(), "security updates pending")
		})
	}
}

func TestParseInstLines(t *testing.T) {
	sim := ParseSimulation(string(testutil.Fixture(t, "apt/ubuntu-22.04/dist-upgrade-sim.txt")))
	login := sim.Upgrades[0]
	assert.Equal(t, Package{
		Name: "login", Current: "1:4.8.1-2ubuntu2.2", Version: "1:4.8.1-2ubuntu2.3", Arch: "amd64",
		Origins:  []string{"Ubuntu:22.04/jammy-updates", "Ubuntu:22.04/jammy-security"},
		Security: true,
	}, login)

	// Debian 12's security suite is "oldstable-security"; trailing
	// dependency notes after the parenthesis are ignored.
	sim = ParseSimulation(string(testutil.Fixture(t, "apt/debian-12/dist-upgrade-sim.txt")))
	for _, p := range sim.Upgrades {
		assert.Equal(t, []string{"Debian-Security:12/oldstable-security"}, p.Origins, p.Name)
		assert.True(t, p.Security)
	}
}

func TestParseNewRemovedAndPhased(t *testing.T) {
	// Constructed: no phasing was captured on any image (PLAN.md §5.1).
	sim := ParseSimulation(`Reading package lists...
The following upgrades have been deferred due to phasing:
  gnome-shell gnome-shell-common
  mutter
The following NEW packages will be installed:
  linux-image-6.8.0-50-generic
Inst linux-image-6.8.0-50-generic (6.8.0-50.51 Ubuntu:24.04/noble-updates [amd64])
Inst curl [8.5.0-2ubuntu10.5] (8.5.0-2ubuntu10.6 Ubuntu:24.04/noble-updates [amd64])
Remv oldpkg [1.0]
`)
	assert.Equal(t, []string{"gnome-shell", "gnome-shell-common", "mutter"}, sim.Phased)
	require.Len(t, sim.Upgrades, 2)
	assert.Empty(t, sim.Upgrades[0].Current, "newly installed")
	assert.Equal(t, "6.8.0-50.51", sim.Upgrades[0].Version)
	assert.False(t, sim.Upgrades[1].Security)
	assert.Equal(t, []string{"oldpkg"}, sim.Removals)
}

func TestStaleLists(t *testing.T) {
	for name, files := range map[string]map[string]time.Time{
		"never":   {},
		"old":     {listsPartial + "/": now.Add(-50 * time.Hour)},
		"stamped": {updateStamp: now.Add(-72 * time.Hour), listsPartial + "/": now.Add(-100 * time.Hour)},
		// A failed apt update touched partial an hour ago; the last good
		// one (the stamp) is three days old.
		"failed update": {updateStamp: now.Add(-72 * time.Hour), listsPartial + "/": now.Add(-time.Hour)},
	} {
		t.Run(name, func(t *testing.T) {
			rep, warnings, err := Run(context.Background(), Deps{FS: platform.OSFS{Root: root(t, files)}, Runner: fixtureRunner(t, "debian-12"), Now: now})
			require.NoError(t, err)
			assert.True(t, rep.ListsStale)
			require.NotEmpty(t, warnings)
			assert.Contains(t, warnings[0], "sudo apt update")
		})
	}
	// The stamp counts when it exists: a fresh one makes old lists fresh.
	files := map[string]time.Time{updateStamp: now.Add(-time.Hour), listsPartial + "/": now.Add(-100 * time.Hour)}
	rep, _, err := Run(context.Background(), Deps{FS: platform.OSFS{Root: root(t, files)}, Runner: fixtureRunner(t, "debian-12"), Now: now})
	require.NoError(t, err)
	assert.False(t, rep.ListsStale)
	assert.Equal(t, now.Add(-time.Hour), rep.ListsUpdated.UTC())
}

func TestRebootRequired(t *testing.T) {
	dir := root(t, map[string]time.Time{listsPartial + "/": {}, rebootRequired: {}})
	require.NoError(t, os.WriteFile(filepath.Join(dir, rebootPkgs), []byte("linux-base\nlibc6\nlinux-base\n"), 0o644))
	runner := fixtureRunner(t, "debian-12")
	runner.Responses["apt-get -s dist-upgrade"] = platformtest.Response{Stdout: "0 upgraded, 0 newly installed, 0 to remove and 0 not upgraded.\n"}
	rep, _, err := Run(context.Background(), Deps{FS: platform.OSFS{Root: dir}, Runner: runner, Now: now})
	require.NoError(t, err)
	assert.True(t, rep.RebootRequired)
	assert.Equal(t, []string{"linux-base", "libc6"}, rep.RebootPackages)
	assert.Zero(t, rep.Security)
	assert.True(t, rep.NeedsAttention())
}

func TestNewerKernelInstalledIsAWarning(t *testing.T) {
	dir := root(t, map[string]time.Time{
		listsPartial + "/": {}, "boot/vmlinuz-6.8.0-45-generic": {}, "boot/vmlinuz-6.8.0-100-generic": {},
		"boot/vmlinuz-6.9.0-1-lowlatency": {},                      // another flavour: not compared
		"boot/vmlinuz-6.1-":               {}, "boot/vmlinuz-": {}, // odd names must not crash
	})
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "proc/sys/kernel"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, osRelease), []byte("6.8.0-45-generic\n"), 0o644))
	runner := fixtureRunner(t, "debian-12")
	runner.Responses["apt-get -s dist-upgrade"] = platformtest.Response{Stdout: ""}
	rep, warnings, err := Run(context.Background(), Deps{FS: platform.OSFS{Root: dir}, Runner: runner, Now: now})
	require.NoError(t, err)
	assert.Equal(t, "6.8.0-45-generic", rep.RunningKernel)
	assert.Equal(t, "6.8.0-100-generic", rep.NewestKernel)
	assert.Equal(t, []string{"running kernel 6.8.0-45-generic, but 6.8.0-100-generic is installed: reboot to use it"}, warnings)
	assert.False(t, rep.NeedsAttention(), "a warning only (PLAN.md §5.1)")
}

func TestWithoutAptIsAWarning(t *testing.T) {
	rep, warnings, err := Run(context.Background(), Deps{FS: platform.OSFS{Root: t.TempDir()}, Runner: &platformtest.FakeRunner{}, Now: now})
	require.NoError(t, err)
	assert.False(t, rep.Available)
	assert.NotNil(t, rep.Upgrades)
	assert.Len(t, warnings, 1)
}

func TestCompareKernels(t *testing.T) {
	assert.Positive(t, CompareKernels("6.8.0-100-generic", "6.8.0-45-generic"))
	assert.Positive(t, CompareKernels("6.1.0-30-amd64", "6.1.0-28-amd64"))
	assert.Negative(t, CompareKernels("5.15.0-9-generic", "6.1.0-1-generic"))
	assert.Zero(t, CompareKernels("6.1.0-28-amd64", "6.1.0-28-amd64"))
}

func TestSimulationRunsInTheCLocale(t *testing.T) {
	runner := fixtureRunner(t, "debian-12")
	_, _, err := Run(context.Background(), Deps{FS: platform.OSFS{Root: t.TempDir()}, Runner: runner, Now: now})
	require.NoError(t, err)
	for _, c := range runner.Cmds() {
		assert.Equal(t, []string{"LC_ALL=C"}, c.Env, c.String())
	}
}

func TestKernelFlavour(t *testing.T) {
	cases := map[string]string{
		"6.8.0-45-generic":     "generic",
		"6.1.0-28-amd64":       "amd64",
		"6.1.0-28-cloud-amd64": "cloud-amd64",
		"6.1.0-28-rt-amd64":    "rt-amd64",
		"6.10.11+bpo-amd64":    "amd64",
		"6.1.0-28":             "",
		"6.1-":                 "",
		"6.1":                  "",
	}
	for v, want := range cases {
		assert.Equal(t, want, flavour(v), v)
	}
}

// A newer cloud kernel next to the running amd64 one is not a pending reboot.
func TestOtherFlavourIsNotNewer(t *testing.T) {
	dir := root(t, map[string]time.Time{
		listsPartial + "/": {}, "boot/vmlinuz-6.1.0-28-amd64": {}, "boot/vmlinuz-6.1.0-30-cloud-amd64": {},
	})
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "proc/sys/kernel"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, osRelease), []byte("6.1.0-28-amd64\n"), 0o644))
	runner := fixtureRunner(t, "debian-12")
	runner.Responses["apt-get -s dist-upgrade"] = platformtest.Response{Stdout: ""}
	rep, warnings, err := Run(context.Background(), Deps{FS: platform.OSFS{Root: dir}, Runner: runner, Now: now})
	require.NoError(t, err)
	assert.Empty(t, warnings)
	assert.Empty(t, rep.NewestKernel)
}
