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
	"github.com/shariffcc/toolwright/internal/tools/cron"
)

func TestRenderCronGolden(t *testing.T) {
	now := time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)
	r, buf := plainRenderer()
	renderCron(r, cron.Report{Jobs: []cron.Job{
		{Schedule: "Every 5 minutes", Next: now.Add(5 * time.Minute), Command: "echo hi", User: "you", Source: "crontab -l:1", Kind: cron.KindCrontab},
		{Schedule: "Every day at 06:25", Next: now.Add(16*time.Hour + 25*time.Minute), Command: "/etc/cron.daily/dpkg", User: "root",
			Source: "/etc/cron.daily/dpkg (/etc/crontab:19)", Kind: cron.KindFolder},
		{Schedule: "Every Sunday at 03:30", Next: now.Add(6*24*time.Hour + 13*time.Hour + 30*time.Minute),
			Command: "test -e /run/systemd/system || SERVICE_MODE=1 /usr/lib/x86_64-linux-gnu/e2fsprogs/e2scrub_all_cron",
			User:    "root", Source: "/etc/cron.d/e2scrub_all:1", Kind: cron.KindCrontab},
		{Schedule: "On day 1 of the month at 00:00", Next: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), Command: "logrotate.service",
			Source: "logrotate.timer", Kind: cron.KindTimer},
		{Schedule: "Every Monday at 00:00", Command: "fstrim.service", Source: "fstrim.timer", Kind: cron.KindTimer},
	}}, now)
	testutil.Golden(t, "cron_plain", buf.Bytes())
}

func TestCronJSON(t *testing.T) {
	isolate(t)
	root := testutil.BootedFS(t).Root
	require.NoError(t, os.MkdirAll(filepath.Join(root, "etc"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "etc/crontab"), testutil.Fixture(t, "cron/debian-12/etc-crontab.txt"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "etc/cron.daily"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "etc/cron.daily/dpkg"), nil, 0o755))

	fx := func(name string) string { return string(testutil.Fixture(t, name)) }
	runner := &platformtest.FakeRunner{
		Installed: map[string]bool{"systemctl": true, "crontab": true},
		Responses: map[string]platformtest.Response{
			"crontab -l": {Stdout: fx("cron/debian-12/crontab-l-user.txt")},
			"systemctl --no-pager list-timers --all --output=json":        {Stdout: fx("systemd/debian-12/list-timers-json.json")},
			"systemctl --user --no-pager list-timers --all --output=json": {Stdout: "[]"},
			"systemctl --no-pager show -p TimersCalendar,TimersMonotonic,Id,LoadState -- systemd-tmpfiles-clean.timer apt-daily.timer " +
				"dpkg-db-backup.timer apt-daily-upgrade.timer e2scrub_all.timer fstrim.timer": {Stdout: fx("systemd/debian-12/timers-show.txt")},
		},
	}
	code, out, stderr := runFake(t, platform.OSFS{Root: root}, runner, "cron", "--json")
	require.Equal(t, apperr.ExitOK, code, stderr)
	var env struct {
		Tool string      `json:"tool"`
		Data cron.Report `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	assert.Equal(t, "cron", env.Tool)

	kinds := map[string]bool{}
	for _, j := range env.Data.Jobs {
		kinds[j.Kind] = true
		if j.Source == "apt-daily.timer" {
			assert.Equal(t, "Every day at 06:00 and 18:00", j.Schedule)
			assert.Equal(t, "OnCalendar=*-*-* 06,18:00:00", j.Expression)
			assert.False(t, j.Next.IsZero())
		}
	}
	assert.True(t, kinds[cron.KindFolder], "cron.daily/dpkg")
	assert.True(t, kinds[cron.KindTimer])
}

func TestNextRun(t *testing.T) {
	now := time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC) // a Sunday
	assert.Equal(t, "-", nextRun(time.Time{}, now))
	assert.Equal(t, "23:59", nextRun(time.Date(2026, 12, 13, 23, 59, 0, 0, time.UTC), now))
	assert.Equal(t, "tomorrow 06:25", nextRun(time.Date(2026, 12, 14, 6, 25, 0, 0, time.UTC), now))
	assert.Equal(t, "tomorrow 14:05", nextRun(time.Date(2026, 12, 14, 14, 5, 0, 0, time.UTC), now), "24h+ away, still tomorrow")
	assert.Equal(t, "Sat 03:30", nextRun(time.Date(2026, 12, 19, 3, 30, 0, 0, time.UTC), now))
	assert.Equal(t, "2026-12-20 03:30", nextRun(time.Date(2026, 12, 20, 3, 30, 0, 0, time.UTC), now), "a week away: the date")
	assert.Equal(t, "2027-01-01 00:00", nextRun(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), now))
}
