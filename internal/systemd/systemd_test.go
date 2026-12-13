package systemd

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

// bootedFS is a fake root with /run/systemd/system, i.e. "systemd is PID 1".
func bootedFS(t *testing.T) platform.FS {
	t.Helper()
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "run", "systemd", "system"), 0o750))
	return platform.OSFS{Root: root}
}

func fixture(t *testing.T, image, name string) []byte {
	t.Helper()
	return testutil.Fixture(t, "systemd/"+image+"/"+name)
}

func TestUnavailableWithoutSystemd(t *testing.T) {
	// A plain container: systemctl is installed, but systemd is not PID 1.
	runner := &platformtest.FakeRunner{Installed: map[string]bool{"systemctl": true}}
	c := Client{Runner: runner, FS: platform.OSFS{Root: t.TempDir()}}

	_, err := c.ListUnits(context.Background(), UnitQuery{})
	assert.True(t, IsUnavailable(err), err)
	_, err = c.Journal(context.Background(), JournalQuery{})
	assert.True(t, IsUnavailable(err), err)
	_, err = c.AnalyzeTime(context.Background())
	assert.True(t, IsUnavailable(err), err)
	assert.Empty(t, runner.Calls(), "nothing may run when systemd is missing")
}

func TestUnavailableWithoutBinary(t *testing.T) {
	c := Client{Runner: &platformtest.FakeRunner{}, FS: bootedFS(t)}
	_, err := c.Blame(context.Background())
	assert.True(t, IsUnavailable(err), err)
	assert.ErrorContains(t, err, "systemd-analyze is not installed")
}

func TestCommandsRunInCLocaleWithScope(t *testing.T) {
	runner := &platformtest.FakeRunner{
		Installed: map[string]bool{"systemctl": true},
		Responses: map[string]platformtest.Response{
			"systemctl --user --machine=alice@.host --no-pager list-units --output=json --type=service --state=failed": {Stdout: "[]"},
		},
	}
	c := Client{Runner: runner, FS: bootedFS(t), Scope: Scope{User: true, Machine: "alice@.host"}}
	units, err := c.ListUnits(context.Background(), UnitQuery{Type: "service", States: []string{"failed"}})
	require.NoError(t, err)
	assert.Empty(t, units)

	cmds := runner.Cmds()
	require.Len(t, cmds, 1)
	// Parsed output must not depend on the user's locale or color settings.
	assert.Contains(t, cmds[0].Env, "LC_ALL=C")
	assert.Contains(t, cmds[0].Env, "SYSTEMD_COLORS=0")
}

func TestListUnitsFixtures(t *testing.T) {
	for _, image := range testutil.FixtureImages {
		t.Run(image, func(t *testing.T) {
			units, err := ParseUnitsJSON(fixture(t, image, "list-units-json.json"))
			require.NoError(t, err)
			assert.Greater(t, len(units), 10)
			assert.Contains(t, units, Unit{Name: "cron.service", Load: "loaded", Active: "active", Sub: "running",
				Description: units[indexOf(units, "cron.service")].Description})

			failed, err := ParseUnitsJSON(fixture(t, image, "list-units-failed-json.json"))
			require.NoError(t, err)
			assert.Equal(t, []Unit{{Name: "twfail.service", Load: "loaded", Active: "failed", Sub: "failed",
				Description: "tw fact check: always fails"}}, failed)
		})
	}
}

func indexOf(units []Unit, name string) int {
	for i, u := range units {
		if u.Name == name {
			return i
		}
	}
	return 0
}

func TestListTimersFixtures(t *testing.T) {
	for _, image := range testutil.FixtureImages {
		t.Run(image, func(t *testing.T) {
			timers, err := ParseTimersJSON(fixture(t, image, "list-timers-json.json"))
			require.NoError(t, err)
			require.NotEmpty(t, timers)
			var apt *Timer
			for i := range timers {
				if timers[i].Unit == "apt-daily.timer" {
					apt = &timers[i]
				}
			}
			require.NotNil(t, apt, "apt-daily.timer")
			assert.Equal(t, "apt-daily.service", apt.Activates)
			// Captured on 2026-12-13: the next run is in the following days.
			assert.Equal(t, 2026, apt.Next.Year())
			assert.True(t, apt.Last.IsZero(), "never ran in a fresh container")
		})
	}
}

func TestShowFixtures(t *testing.T) {
	for _, image := range testutil.FixtureImages {
		t.Run(image, func(t *testing.T) {
			p := ParseShow(fixture(t, image, "show-twfail.txt"))
			assert.Equal(t, "failed", p["ActiveState"])
			assert.Equal(t, "exit-code", p["Result"])
			n, ok := p.Int("NRestarts")
			assert.True(t, ok)
			assert.Zero(t, n)
			_, ok = p.Int("MemoryCurrent")
			assert.False(t, ok, "[not set]")

			cron := ParseShow(fixture(t, image, "show-cron.txt"))
			pid, ok := cron.Int("MainPID")
			assert.True(t, ok)
			assert.Positive(t, pid)
			assert.Equal(t, 2026, cron.Time("ActiveEnterTimestamp").Year())

			assert.Equal(t, "not-found", ParseShow(fixture(t, image, "show-missing.txt"))["LoadState"])
		})
	}
}

func TestShowMissingUnitIsNotFound(t *testing.T) {
	runner := &platformtest.FakeRunner{
		Installed: map[string]bool{"systemctl": true},
		Responses: map[string]platformtest.Response{
			"systemctl --no-pager show -p ActiveState,LoadState -- nosuchunit.service": {
				Stdout: string(fixture(t, "debian-12", "show-missing.txt")),
			},
		},
	}
	_, err := Client{Runner: runner, FS: bootedFS(t)}.Show(context.Background(), "nosuchunit.service", "ActiveState")
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestPropertiesTime(t *testing.T) {
	p := Properties{"A": "n/a", "B": "", "C": "garbage"}
	assert.True(t, p.Time("A").IsZero())
	assert.True(t, p.Time("B").IsZero())
	assert.True(t, p.Time("C").IsZero())
	assert.True(t, p.Time("missing").IsZero())
}

func TestJournalFixtures(t *testing.T) {
	for _, image := range testutil.FixtureImages {
		t.Run(image, func(t *testing.T) {
			entries := ParseJournalJSON(fixture(t, image, "journal-twfail-json.json"))
			require.NotEmpty(t, entries)
			last := entries[len(entries)-1]
			// Logged by PID 1 (_SYSTEMD_UNIT=init.scope) about twfail.service.
			for _, e := range entries {
				assert.Equal(t, "twfail.service", e.Unit, e.Message)
			}
			assert.Equal(t, 2026, last.Time.Year())
			assert.NotEmpty(t, last.Message)
			assert.GreaterOrEqual(t, last.Priority, 0)
		})
	}
}

func TestJournalSSHDFixtures(t *testing.T) {
	for _, image := range testutil.FixtureImages {
		t.Run(image, func(t *testing.T) {
			entries := ParseJournalJSON(testutil.Fixture(t, "ssh/"+image+"/sshd-journal-json.json"))
			var failed int
			for _, e := range entries {
				assert.Equal(t, "sshd", e.Identifier)
				if len(e.Message) > 6 && e.Message[:6] == "Failed" {
					failed++
				}
			}
			assert.Equal(t, 2, failed, "one wrong password, one unknown user")
		})
	}
}

func TestJournalByteArrayMessage(t *testing.T) {
	// Non-UTF-8 messages come as arrays of byte values.
	data := []byte(`{"__REALTIME_TIMESTAMP":"1797152262026559","MESSAGE":[104,105,255],"PRIORITY":"3","_PID":"12"}` + "\n" + `not json` + "\n")
	entries := ParseJournalJSON(data)
	require.Len(t, entries, 1)
	assert.Equal(t, "hi\xff", entries[0].Message)
	assert.Equal(t, 3, entries[0].Priority)
	assert.Equal(t, 12, entries[0].PID)
}

func TestJournalArgs(t *testing.T) {
	want := "journalctl --no-pager --quiet --output=json --unit=ssh.service --identifier=sshd --identifier=sshd-session --lines=50 --since=-24h --priority=err"
	runner := &platformtest.FakeRunner{
		Installed: map[string]bool{"journalctl": true},
		Responses: map[string]platformtest.Response{want: {Stdout: ""}},
	}
	_, err := Client{Runner: runner, FS: bootedFS(t)}.Journal(context.Background(), JournalQuery{
		Units: []string{"ssh.service"}, Identifiers: []string{"sshd", "sshd-session"},
		Lines: 50, Since: "-24h", Priority: "err",
	})
	require.NoError(t, err)
	assert.Equal(t, []string{want}, runner.Calls())
}

func TestJournalMatchesComeAfterDashDash(t *testing.T) {
	want := "journalctl --no-pager --quiet --output=json --lines=10 -- _SYSTEMD_USER_UNIT=app.service _UID=1000 + USER_UNIT=app.service _UID=1000"
	runner := &platformtest.FakeRunner{
		Installed: map[string]bool{"journalctl": true},
		Responses: map[string]platformtest.Response{want: {Stdout: ""}},
	}
	_, err := Client{Runner: runner, FS: bootedFS(t)}.Journal(context.Background(), JournalQuery{
		Lines: 10, Matches: []string{"_SYSTEMD_USER_UNIT=app.service", "_UID=1000", "+", "USER_UNIT=app.service", "_UID=1000"},
	})
	require.NoError(t, err)
	assert.Equal(t, []string{want}, runner.Calls())
}

func TestSystemJournalReadable(t *testing.T) {
	assert.True(t, SystemJournalReadable(0, nil))
	assert.True(t, SystemJournalReadable(1000, []string{"users", "adm"}))
	assert.True(t, SystemJournalReadable(1000, []string{"systemd-journal"}))
	assert.False(t, SystemJournalReadable(1000, []string{"users", "docker"}))
	assert.False(t, SystemJournalReadable(1000, []string{"wheel"}), "not a journal group on Debian/Ubuntu")
}

func TestCanReadSystemJournalMatchesProcess(t *testing.T) {
	// Root can always read it; anyone else depends on the process's groups,
	// which this test cannot choose, so only check it does not panic.
	got := CanReadSystemJournal()
	if os.Geteuid() == 0 {
		assert.True(t, got)
	}
}

// Field order and the shapes journalctl -o json uses for one value.
func TestParseJournalFields(t *testing.T) {
	lines := strings.Join([]string{
		// User manager logging about a user unit.
		`{"_SYSTEMD_UNIT":"user@1000.service","_SYSTEMD_USER_UNIT":"init.scope","USER_UNIT":"app.service","MESSAGE":"Started app"}`,
		// A service logging for itself.
		`{"_SYSTEMD_UNIT":"cron.service","MESSAGE":"hello"}`,
		// A field present twice becomes an array; the first value is used.
		`{"_SYSTEMD_UNIT":"a.service","SYSLOG_IDENTIFIER":["first","second"],"MESSAGE":[[104,105],[120]]}`,
		// Invalid UTF-8 is an array of byte values.
		`{"MESSAGE":[104,255,105]}`,
	}, "\n")
	e := ParseJournalJSON([]byte(lines))
	require.Len(t, e, 4)
	assert.Equal(t, "app.service", e[0].Unit)
	assert.Equal(t, "cron.service", e[1].Unit)
	assert.Equal(t, "first", e[2].Identifier)
	assert.Equal(t, "hi", e[2].Message)
	assert.Equal(t, "h\xffi", e[3].Message)
}

// A unit name starting with "-" (like "-.mount") is passed after "--".
func TestShowPassesUnitAfterDoubleDash(t *testing.T) {
	runner := &platformtest.FakeRunner{
		Installed: map[string]bool{"systemctl": true},
		Responses: map[string]platformtest.Response{
			"systemctl --no-pager show -p ActiveState,LoadState -- -.mount": {Stdout: "ActiveState=active\nLoadState=loaded\n"},
		},
	}
	p, err := Client{Runner: runner, FS: bootedFS(t)}.Show(context.Background(), "-.mount", "ActiveState")
	require.NoError(t, err)
	assert.Equal(t, "active", p["ActiveState"])
}

func TestAnalyzeFixtures(t *testing.T) {
	for _, image := range testutil.FixtureImages {
		t.Run(image, func(t *testing.T) {
			bt, err := ParseAnalyzeTime(string(fixture(t, image, "analyze-time.txt")))
			require.NoError(t, err)
			assert.Positive(t, bt.Userspace)
			assert.Zero(t, bt.Firmware, "containers have no firmware phase")
			assert.Equal(t, bt.Userspace, bt.Total)
			assert.Equal(t, "graphical.target", bt.Target)

			blame, err := ParseBlame(string(fixture(t, image, "analyze-blame.txt")))
			require.NoError(t, err)
			assert.Len(t, blame, 15)
			assert.GreaterOrEqual(t, blame[0].Took, blame[1].Took, "slowest first")

			chain, err := ParseCriticalChain(string(fixture(t, image, "analyze-critical-chain.txt")))
			require.NoError(t, err)
			require.NotEmpty(t, chain)
			assert.Equal(t, ChainLink{Unit: "graphical.target", At: chain[0].At}, chain[0])
			assert.Equal(t, 1, chain[1].Depth)
			assert.Equal(t, "multi-user.target", chain[1].Unit)
			for i := 1; i < len(chain); i++ {
				assert.Equal(t, i, chain[i].Depth, chain[i].Unit)
			}
		})
	}
}

// The same tree in the C locale (what tw runs) and in a UTF-8 locale,
// including "├─" branches with a "│" column in front of their children.
func TestParseCriticalChainBothLocales(t *testing.T) {
	want := []ChainLink{
		{Unit: "graphical.target", At: 262 * time.Millisecond},
		{Unit: "multi-user.target", Depth: 1, At: 262 * time.Millisecond},
		{Unit: "ssh.service", Depth: 2, At: 200 * time.Millisecond, Took: 50 * time.Microsecond},
		{Unit: "network.target", Depth: 3, At: 190 * time.Millisecond},
		{Unit: "systemd-logind.service", Depth: 2, At: 234 * time.Millisecond, Took: 27 * time.Millisecond},
	}
	ascii := "The time when unit became active or started is printed after the \"@\" character.\n" +
		"The time the unit took to start is printed after the \"+\" character.\n\n" +
		"graphical.target @262ms\n" +
		"`-multi-user.target @262ms\n" +
		"  |-ssh.service @200ms +50us\n" +
		"  | `-network.target @190ms\n" +
		"  `-systemd-logind.service @234ms +27ms\n"
	utf8 := strings.NewReplacer("`-", "\u2514\u2500", "|-", "\u251c\u2500", "| ", "\u2502 ", "+50us", "+50\u00b5s").Replace(ascii)
	for name, out := range map[string]string{"C": ascii, "UTF-8": utf8} {
		got, err := ParseCriticalChain(out)
		require.NoError(t, err, name)
		assert.Equal(t, want, got, name)
	}
}

func TestParseAnalyzeTimeFullBoot(t *testing.T) {
	out := "Startup finished in 3.120s (firmware) + 1.002s (loader) + 2.5s (kernel) + 1min 9.8s (userspace) = 1min 16.422s\n" +
		"graphical.target reached after 1min 9.7s in userspace.\n"
	bt, err := ParseAnalyzeTime(out)
	require.NoError(t, err)
	assert.Equal(t, BootTimes{
		Firmware: 3120 * time.Millisecond, Loader: 1002 * time.Millisecond, Kernel: 2500 * time.Millisecond,
		Userspace: 69800 * time.Millisecond, Total: 76422 * time.Millisecond,
		Target: "graphical.target", TargetAt: 69700 * time.Millisecond,
	}, bt)

	_, err = ParseAnalyzeTime("something else")
	assert.Error(t, err)
}

func TestBootNotFinished(t *testing.T) {
	runner := &platformtest.FakeRunner{
		Installed: map[string]bool{"systemd-analyze": true},
		Responses: map[string]platformtest.Response{"systemd-analyze time": {
			ExitCode: 1,
			Stderr:   "Bootup is not yet finished (org.freedesktop.systemd1.Manager.FinishTimestampMonotonic=0).\nPlease try again later.\n",
		}},
	}
	_, err := Client{Runner: runner, FS: bootedFS(t)}.AnalyzeTime(context.Background())
	assert.ErrorIs(t, err, ErrBootNotFinished)
}

func TestParseDuration(t *testing.T) {
	cases := map[string]time.Duration{
		"84ms":         84 * time.Millisecond,
		"2.345s":       2345 * time.Millisecond,
		"1min 2.345s":  time.Minute + 2345*time.Millisecond,
		"1h 5min":      time.Hour + 5*time.Minute,
		"2d 3h":        51 * time.Hour,
		"123us":        123 * time.Microsecond,
		"5":            5 * time.Second,
		" 9ms":         9 * time.Millisecond,
		"1w":           7 * 24 * time.Hour,
		"500\u00b5s":   500 * time.Microsecond, // MICRO SIGN
		"7\u03bcs":     7 * time.Microsecond,   // GREEK SMALL LETTER MU
		"3min 0.001s ": 3*time.Minute + time.Millisecond,
	}
	for in, want := range cases {
		got, err := ParseDuration(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	for _, bad := range []string{"", "ms", "abc", "-1s"} {
		_, err := ParseDuration(bad)
		assert.Error(t, err, bad)
	}
}

func TestTimersAndChainWrappers(t *testing.T) {
	runner := &platformtest.FakeRunner{
		Installed: map[string]bool{"systemctl": true, "systemd-analyze": true},
		Responses: map[string]platformtest.Response{
			"systemctl --no-pager list-timers --all --output=json": {
				Stdout: string(fixture(t, "ubuntu-24.04", "list-timers-json.json")),
			},
			"systemd-analyze critical-chain --no-pager -- graphical.target": {
				Stdout: string(fixture(t, "ubuntu-24.04", "analyze-critical-chain.txt")),
			},
		},
	}
	c := Client{Runner: runner, FS: bootedFS(t)}
	timers, err := c.ListTimers(context.Background())
	require.NoError(t, err)
	assert.NotEmpty(t, timers)
	chain, err := c.CriticalChain(context.Background(), "graphical.target")
	require.NoError(t, err)
	assert.Equal(t, "graphical.target", chain[0].Unit)
}

// One show call for many units: blocks in argument order, a missing unit
// included (real output from all three releases).
func TestShowManyOnRealOutput(t *testing.T) {
	const props = "Id,Description,LoadState,ActiveState,SubState,Result,NRestarts,MainPID,MemoryCurrent,ActiveEnterTimestamp,StateChangeTimestamp"
	units := []string{"cron.service", "twfail.service", "twloop.service", "nosuchunit.service"}
	for _, image := range testutil.FixtureImages {
		t.Run(image, func(t *testing.T) {
			runner := &platformtest.FakeRunner{
				Installed: map[string]bool{"systemctl": true},
				Responses: map[string]platformtest.Response{
					"systemctl --no-pager show -p " + props + " -- " + strings.Join(units, " "): {Stdout: string(fixture(t, image, "show-multi.txt"))},
				},
			}
			got, err := Client{Runner: runner, FS: bootedFS(t)}.ShowMany(context.Background(), units, strings.Split(props, ",")...)
			require.NoError(t, err)
			require.Len(t, got, 4)
			for i, u := range units {
				assert.Equal(t, u, got[i]["Id"])
			}
			assert.Equal(t, "running", got[0]["SubState"])
			assert.Equal(t, "failed", got[1]["ActiveState"])
			assert.Equal(t, "auto-restart", got[2]["SubState"], "between restarts")
			assert.Equal(t, "activating", got[2]["ActiveState"])
			assert.Equal(t, "not-found", got[3]["LoadState"])
			_, ok := got[1].Int("MemoryCurrent")
			assert.False(t, ok, "[not set]")
		})
	}
}

func TestParseShowRepeatedProperty(t *testing.T) {
	blocks := ParseShowMany(fixture(t, "ubuntu-24.04", "timers-show.txt"))
	require.NotEmpty(t, blocks)
	var tmp Properties
	for _, b := range blocks {
		if b["Id"] == "systemd-tmpfiles-clean.timer" {
			tmp = b
		}
	}
	require.NotNil(t, tmp)
	assert.Len(t, tmp.Values("TimersMonotonic"), 2)
	assert.Nil(t, tmp.Values("TimersCalendar"))
}

// A glob that matches nothing gives no block at all: that is not found.
func TestShowManyCountMismatchIsNotFound(t *testing.T) {
	runner := &platformtest.FakeRunner{
		Installed: map[string]bool{"systemctl": true},
		Responses: map[string]platformtest.Response{"systemctl --no-pager show -p Id,LoadState -- zz*": {Stdout: ""}},
	}
	_, err := Client{Runner: runner, FS: bootedFS(t)}.ShowMany(context.Background(), []string{"zz*"}, "Id", "LoadState")
	assert.ErrorIs(t, err, ErrNotFound)
}

// Times of a minute or more are printed in several parts.
func TestCriticalChainMultiPartDurations(t *testing.T) {
	chain, err := ParseCriticalChain("graphical.target @1min 2.345s\n`-docker.service @1min 2.345s +1min 30.5s\n")
	require.NoError(t, err)
	require.Len(t, chain, 2)
	want := time.Minute + 2345*time.Millisecond
	assert.Equal(t, want, chain[0].At)
	assert.Equal(t, want, chain[1].At)
	assert.Equal(t, time.Minute+30500*time.Millisecond, chain[1].Took)
}
