package cron

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/platform/platformtest"
	"github.com/shariffcc/toolwright/internal/systemd"
	"github.com/shariffcc/toolwright/internal/testutil"
)

var images = []string{"debian-12", "ubuntu-22.04", "ubuntu-24.04"}

// now is a Sunday afternoon, the day the fixtures were captured.
var now = time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)

// fakeTimers answers with parsed `systemctl` fixtures.
type fakeTimers struct {
	list  []systemd.Timer
	props []systemd.Properties
	err   error
}

func (f fakeTimers) ListTimers(context.Context) ([]systemd.Timer, error) { return f.list, f.err }

func (f fakeTimers) ShowMany(context.Context, []string, ...string) ([]systemd.Properties, error) {
	return f.props, nil
}

func fixtureTimers(t *testing.T, image string) fakeTimers {
	t.Helper()
	list, err := systemd.ParseTimersJSON(testutil.Fixture(t, "systemd/"+image+"/list-timers-json.json"))
	require.NoError(t, err)
	return fakeTimers{list: list, props: systemd.ParseShowMany(testutil.Fixture(t, "systemd/"+image+"/timers-show.txt"))}
}

// fakeRoot builds a filesystem like the fixture image's: /etc/crontab,
// /etc/cron.d, a cron.daily folder as Debian ships it, and tester's spool
// crontab.
func fakeRoot(t *testing.T, image string) string {
	t.Helper()
	root := t.TempDir()
	write := func(name, content string, mode os.FileMode) {
		p := filepath.Join(root, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(content), mode))
	}
	write("etc/crontab", string(testutil.Fixture(t, "cron/"+image+"/etc-crontab.txt")), 0o644)
	// cron-d-files.txt is every /etc/cron.d file, each after "## <path>".
	for _, section := range strings.Split(string(testutil.Fixture(t, "cron/"+image+"/cron-d-files.txt")), "## ")[1:] {
		path, body, _ := strings.Cut(section, "\n")
		write(path, body, 0o644)
	}
	write("etc/cron.d/.placeholder", "# keeps the folder\n", 0o644)
	write("etc/cron.daily/apt-compat", "#!/bin/sh\n", 0o755)
	write("etc/cron.daily/dpkg", "#!/bin/sh\n", 0o755)
	write("etc/cron.daily/.placeholder", "", 0o644)
	write("etc/cron.daily/not-executable", "#!/bin/sh\n", 0o644)
	write("var/spool/cron/crontabs/tester", string(testutil.Fixture(t, "cron/"+image+"/cron-spool-tester.txt")), 0o600)
	return root
}

func find(t *testing.T, jobs []Job, source string) Job {
	t.Helper()
	for _, j := range jobs {
		if j.Source == source {
			return j
		}
	}
	t.Fatalf("no job from %s in %+v", source, jobs)
	return Job{}
}

func TestListOnRealFiles(t *testing.T) {
	for _, image := range images {
		t.Run(image, func(t *testing.T) {
			rep, warnings := List(context.Background(), Deps{
				FS: platform.OSFS{Root: fakeRoot(t, image)}, IsRoot: true,
				Timers: fixtureTimers(t, image), Now: now, RootUID: os.Getuid(),
			})
			assert.Empty(t, warnings)

			first := find(t, rep.Jobs, "/var/spool/cron/crontabs/tester:4")
			assert.Equal(t, "echo hi", first.Command)
			assert.Equal(t, "tester", first.User)
			assert.Equal(t, "Every 5 minutes", first.Schedule)
			assert.Equal(t, now.Add(5*time.Minute), first.Next)

			e2 := find(t, rep.Jobs, "/etc/cron.d/e2scrub_all:1")
			assert.Equal(t, "root", e2.User)
			assert.Equal(t, "Every Sunday at 03:30", e2.Schedule)
			assert.Equal(t, "30 3 * * 0", e2.Expression)

			// Folder scripts take the /etc/crontab run-parts line's schedule;
			// that line itself is not listed.
			dpkg := find(t, rep.Jobs, "/etc/cron.daily/dpkg (/etc/crontab:"+crontabLine(t, image, "cron.daily")+")")
			assert.Equal(t, KindFolder, dpkg.Kind)
			assert.Equal(t, "Every day at 06:25", dpkg.Schedule)
			assert.Equal(t, time.Date(2026, 12, 14, 6, 25, 0, 0, time.UTC), dpkg.Next)
			for _, j := range rep.Jobs {
				assert.NotContains(t, j.Command, "run-parts")
				assert.NotContains(t, j.Source, "not-executable")
				assert.NotContains(t, j.Source, "placeholder")
			}

			// apt-daily.timer says 06,18:00 but its randomized next run is
			// what systemd reports.
			apt := find(t, rep.Jobs, "apt-daily.timer")
			assert.Equal(t, KindTimer, apt.Kind)
			assert.Equal(t, "Every day at 06:00 and 18:00", apt.Schedule)
			assert.Equal(t, "apt-daily.service", apt.Command)
			assert.Empty(t, apt.User)

			fstrim := find(t, rep.Jobs, "fstrim.timer")
			assert.Equal(t, "Every Monday at 00:00", fstrim.Schedule)
			assert.True(t, fstrim.Next.IsZero(), "not scheduled in a container")
			assert.Equal(t, fstrim, rep.Jobs[len(rep.Jobs)-1], "jobs without a next run come last")

			tmp := find(t, rep.Jobs, "systemd-tmpfiles-clean.timer")
			assert.Equal(t, "1d after the last run started; 15min after boot", tmp.Schedule)
			assert.Equal(t, "OnUnitActiveUSec=1d; OnBootUSec=15min", tmp.Expression)

			for i := 1; i < len(rep.Jobs); i++ {
				a, b := rep.Jobs[i-1].Next, rep.Jobs[i].Next
				if !b.IsZero() {
					assert.False(t, a.IsZero() || a.After(b), "sorted by next run")
				}
			}
		})
	}
}

// crontabLine returns the /etc/crontab line number that runs a folder.
func crontabLine(t *testing.T, image, folder string) string {
	t.Helper()
	lines := strings.Split(string(testutil.Fixture(t, "cron/"+image+"/etc-crontab.txt")), "\n")
	for i, l := range lines {
		if strings.Contains(l, "/etc/"+folder) {
			return strconv.Itoa(i + 1)
		}
	}
	t.Fatalf("no %s line", folder)
	return ""
}

func TestAnacronRunsTheFolders(t *testing.T) {
	root := fakeRoot(t, "debian-12")
	require.NoError(t, os.MkdirAll(filepath.Join(root, "usr/sbin"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "usr/sbin/anacron"), nil, 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "etc/cron.hourly"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "etc/cron.hourly/sync"), nil, 0o755))

	rep, _ := List(context.Background(), Deps{FS: platform.OSFS{Root: root}, IsRoot: true, Now: now, RootUID: os.Getuid()})
	dpkg := find(t, rep.Jobs, "/etc/cron.daily/dpkg (/etc/crontab:19)")
	assert.Equal(t, "Daily, by anacron", dpkg.Schedule)
	assert.Empty(t, dpkg.Expression)
	assert.True(t, dpkg.Next.IsZero())
	// cron.hourly has no anacron guard: cron still runs it.
	hourly := find(t, rep.Jobs, "/etc/cron.hourly/sync (/etc/crontab:18)")
	assert.Equal(t, "Every hour at :17", hourly.Schedule)
	assert.Equal(t, now.Add(17*time.Minute), hourly.Next)
}

func TestOwnCrontabWhenNotRoot(t *testing.T) {
	root := t.TempDir()
	runner := &platformtest.FakeRunner{
		Installed: map[string]bool{"crontab": true},
		Responses: map[string]platformtest.Response{
			"crontab -l": {Stdout: string(testutil.Fixture(t, "cron/debian-12/crontab-l-user.txt"))},
		},
	}
	rep, warnings := List(context.Background(), Deps{FS: platform.OSFS{Root: root}, Runner: runner, User: "you", Now: now, RootUID: os.Getuid()})
	require.Len(t, rep.Jobs, 1)
	assert.Equal(t, "you", rep.Jobs[0].User)
	assert.Equal(t, "crontab -l:1", rep.Jobs[0].Source)
	assert.Equal(t, []string{"other users' crontabs are not listed: they need root (run with sudo)"}, warnings)
}

func TestNoCrontabIsNoJobs(t *testing.T) {
	// crontab -l exits 1 with "no crontab for <user>" on stderr.
	runner := &platformtest.FakeRunner{
		Installed: map[string]bool{"crontab": true},
		Responses: map[string]platformtest.Response{
			"crontab -l": {ExitCode: 1, Stderr: string(testutil.Fixture(t, "cron/debian-12/crontab-l-none.txt"))},
		},
	}
	rep, warnings := List(context.Background(), Deps{FS: platform.OSFS{Root: t.TempDir()}, Runner: runner, User: "you", Now: now, RootUID: os.Getuid()})
	assert.Empty(t, rep.Jobs)
	assert.NotNil(t, rep.Jobs, "[] in JSON, never null")
	assert.Len(t, warnings, 1, "only the other-users note")
}

func TestCronDNamesCronIgnores(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"backup.cron", ".placeholder", "job.dpkg-old", "good_job-1"} {
		require.NoError(t, os.MkdirAll(filepath.Join(root, "etc/cron.d"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(root, "etc/cron.d", name), []byte("0 1 * * * root true\n"), 0o644))
	}
	rep, warnings := List(context.Background(), Deps{FS: platform.OSFS{Root: root}, IsRoot: true, Now: now, RootUID: os.Getuid()})
	require.Len(t, rep.Jobs, 1)
	assert.Equal(t, "/etc/cron.d/good_job-1:1", rep.Jobs[0].Source)
	assert.Equal(t, []string{"/etc/cron.d/backup.cron is ignored by cron: file names there may only have letters, digits, _ and -"}, warnings)
}

func TestFolderWithoutRunPartsLineWarns(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "etc/cron.weekly"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "etc/cron.weekly/report"), nil, 0o755))
	rep, warnings := List(context.Background(), Deps{FS: platform.OSFS{Root: root}, IsRoot: true, Now: now, RootUID: os.Getuid()})
	assert.Empty(t, rep.Jobs)
	assert.Equal(t, []string{"/etc/cron.weekly/report is not run: no line in /etc/crontab runs /etc/cron.weekly"}, warnings)
}

func TestParseCrontabLines(t *testing.T) {
	var c collector
	entries := c.parse("f", []byte(strings.Join([]string{
		"# comment",
		"SHELL=/bin/bash",
		"CRON_TZ=Europe/Berlin",
		"MAILTO = admin",
		"@reboot   /usr/local/bin/start   --now",
		"0 2 * * * date +\\%F > /tmp/x % stdin text",
		"61 * * * * bad minute",
		"* * *",
		"bogus line",
	}, "\n")), false)
	require.Len(t, entries, 2)
	assert.True(t, entries[0].sched.Reboot)
	assert.Equal(t, "/usr/local/bin/start   --now", entries[0].command, "the command's own spacing is kept")
	assert.Equal(t, 5, entries[0].line)
	assert.Equal(t, "date +%F > /tmp/x", entries[1].command, `"\%" is "%", and an unescaped "%" ends the command`)
	assert.Equal(t, []string{
		"f:3: CRON_TZ is not supported by Debian's cron: times are in the system time zone",
		`f:7: schedule "61 * * * *": minute: 61 is out of range 0-59, skipped`,
		"f:8: too few fields, skipped",
		"f:9: not a job or a variable, skipped",
	}, c.warnings)
}

func TestParseUserField(t *testing.T) {
	var c collector
	entries := c.parse("f", []byte("@daily backup /usr/bin/backup\n0 1 * * * root\n"), true)
	require.Len(t, entries, 1)
	assert.Equal(t, "backup", entries[0].user)
	assert.Equal(t, "/usr/bin/backup", entries[0].command)
	assert.Equal(t, []string{"f:2: too few fields, skipped"}, c.warnings)
}

func TestDescribeCalendar(t *testing.T) {
	cases := map[string]string{
		"*-*-* 00:00:00":         "every day at 00:00",
		"*-*-* 06,18:00:00":      "every day at 06:00 and 18:00",
		"Mon *-*-* 00:00:00":     "every Monday at 00:00",
		"*-*-01 00:00:00":        "on day 1 of the month at 00:00",
		"Mon..Fri *-*-* 9:00:00": "Mon..Fri *-*-* 9:00:00", // not a common form: as written
		"*-*-* *:00/15:00":       "*-*-* *:00/15:00",
	}
	for expr, want := range cases {
		assert.Equal(t, want, describeCalendar(expr), expr)
	}
}

func TestTimersUnavailableWarnsOnce(t *testing.T) {
	gone := fakeTimers{err: systemd.ErrUnavailable}
	_, warnings := List(context.Background(), Deps{
		FS: platform.OSFS{Root: t.TempDir()}, IsRoot: true, Timers: gone, UserTimers: gone, UserTimersOwner: "you", Now: now, RootUID: os.Getuid(),
	})
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "system timers skipped")
}

func TestRunPartsDir(t *testing.T) {
	assert.Equal(t, "/etc/cron.daily", runPartsDir("test -x /usr/sbin/anacron || ( cd / && run-parts --report /etc/cron.daily )"))
	assert.Equal(t, "/etc/cron.hourly", runPartsDir("cd / && run-parts --report /etc/cron.hourly"))
	assert.Empty(t, runPartsDir("/usr/bin/backup /etc/cron.daily"))
}

// Files cron would skip are warned about, not listed with a next run.
func TestCronDFilesCronIgnores(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "etc/cron.d")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	write := func(name string, mode os.FileMode) {
		p := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(p, []byte("0 1 * * * root true\n"), 0o600))
		require.NoError(t, os.Chmod(p, mode)) // past the umask
	}
	write("ok", 0o644)
	write("groupw", 0o664)
	write("linked", 0o644)
	require.NoError(t, os.Link(filepath.Join(dir, "linked"), filepath.Join(root, "other-name")))
	// A symlink owned by root (here: by the "root" of the test) is followed.
	require.NoError(t, os.WriteFile(filepath.Join(root, "target"), []byte("0 2 * * * root true\n"), 0o644))
	require.NoError(t, os.Symlink(filepath.Join(root, "target"), filepath.Join(dir, "via-link")))

	rep, warnings := List(context.Background(), Deps{FS: platform.OSFS{Root: root}, IsRoot: true, Now: now, RootUID: os.Getuid()})
	var sources []string
	for _, j := range rep.Jobs {
		sources = append(sources, j.Source)
	}
	assert.ElementsMatch(t, []string{"/etc/cron.d/ok:1", "/etc/cron.d/via-link:1"}, sources)
	assert.ElementsMatch(t, []string{
		"/etc/cron.d/groupw is ignored by cron: writable by group or others",
		"/etc/cron.d/linked is ignored by cron: it has more than one hard link",
	}, warnings)

	// Owned by someone other than root: every file is ignored.
	_, warnings = List(context.Background(), Deps{FS: platform.OSFS{Root: root}, IsRoot: true, Now: now, RootUID: os.Getuid() + 1})
	assert.Contains(t, warnings, "/etc/cron.d/ok is ignored by cron: not owned by root")
	assert.Contains(t, warnings, "/etc/cron.d/via-link is ignored by cron: a symlink not owned by root")
}

func TestCronCommandPercent(t *testing.T) {
	cases := map[string]string{
		`date +%F`:          "date +",
		`date +\%F`:         "date +%F",
		`echo \\%stdin`:     `echo \\`, // the second backslash is the escaped one
		`echo \n done`:      `echo \n done`,
		`tail\`:             `tail\`,
		`mail -s hi % body`: "mail -s hi",
	}
	for in, want := range cases {
		assert.Equal(t, want, cronCommand(in), in)
	}
}

func TestSameTimeSortsByFileThenLineNumber(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "etc"), 0o755))
	var lines []string
	for range 10 {
		lines = append(lines, "0 1 * * * root true")
	}
	require.NoError(t, os.WriteFile(filepath.Join(root, "etc/crontab"), []byte(strings.Join(lines, "\n")), 0o644))
	rep, _ := List(context.Background(), Deps{FS: platform.OSFS{Root: root}, IsRoot: true, Now: now, RootUID: os.Getuid()})
	require.Len(t, rep.Jobs, 10)
	assert.Equal(t, "/etc/crontab:9", rep.Jobs[8].Source)
	assert.Equal(t, "/etc/crontab:10", rep.Jobs[9].Source)
}

func TestOverlongLineStopsWithAWarning(t *testing.T) {
	var c collector
	c.parse("f", []byte("0 1 * * * true\n"+strings.Repeat("x", 2<<20)+"\n"), false)
	require.Len(t, c.warnings, 1)
	assert.Contains(t, c.warnings[0], "f: reading stopped")
}
