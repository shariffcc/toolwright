package cli

import (
	"context"
	"time"

	"github.com/spf13/cobra"

	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/systemd"
	"github.com/shariffcc/toolwright/internal/tools/cron"
)

func newCronCmd(a *app) *cobra.Command {
	return &cobra.Command{
		Use:   "cron",
		Short: "Every scheduled job in plain English: crontabs and systemd timers",
		Long: "List the jobs from your crontab, /etc/crontab, /etc/cron.d, the\n" +
			"/etc/cron.{hourly,daily,weekly,monthly} folders and systemd timers (the\n" +
			"system's and yours), soonest first, with the schedule in plain English.\n" +
			"Other users' crontabs need root. Read-only.",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			rep, warnings := a.cronReport(cmd.Context())
			now := time.Now()
			return a.emit(result{
				Data:     rep,
				Warnings: warnings,
				Human:    func(r *output.Renderer) { renderCron(r, rep, now) },
			})
		},
	}
}

// cronReport is shared by `tw cron` and the MCP cron tool.
func (a *app) cronReport(ctx context.Context) (cron.Report, []string) {
	d := cron.Deps{
		FS: a.fs, Runner: a.runner, IsRoot: a.id.IsRoot, User: a.id.Username,
		Timers: a.systemd(systemd.Scope{}),
		Now:    time.Now(),
	}
	// The user's own timers, or under sudo the invoking user's. Root
	// without sudo has no user manager worth asking.
	if scope, err := userScope(a.id, true); err == nil {
		d.UserTimers, d.UserTimersOwner = a.systemd(scope), a.id.Username
	}
	return cron.List(ctx, d)
}

func renderCron(r *output.Renderer, rep cron.Report, now time.Time) {
	if len(rep.Jobs) == 0 {
		r.Note("no scheduled jobs")
		return
	}
	rows := make([][]string, 0, len(rep.Jobs))
	for _, j := range rep.Jobs {
		user := j.User
		if user == "" {
			user = "-"
		}
		rows = append(rows, []string{nextRun(j.Next, now), j.Schedule, shorten(j.Command, 50), user, j.Source})
	}
	r.Table(output.Table{Headers: []string{"Next", "Schedule", "Command", "User", "Source"}, Rows: rows})
}

// nextRun shows a run's day unless it is today: "14:05", "tomorrow 06:25",
// "Sun 03:30" within a week, "2027-01-01 00:00" further out, "-" for none.
// Days are calendar days in now's time zone.
func nextRun(t, now time.Time) string {
	if t.IsZero() {
		return "-"
	}
	t = t.In(now.Location())
	days := calendarDays(now, t)
	switch {
	case days == 0:
		return t.Format("15:04")
	case days == 1:
		return t.Format("tomorrow 15:04")
	case days < 7:
		return t.Format("Mon 15:04")
	}
	return t.Format("2006-01-02 15:04")
}

// calendarDays counts midnights from a to b (0 = same day). Dates are
// compared at noon UTC, so a daylight saving change cannot shift the count.
func calendarDays(a, b time.Time) int {
	day := func(t time.Time) time.Time {
		y, m, d := t.Date()
		return time.Date(y, m, d, 12, 0, 0, 0, time.UTC)
	}
	return int(day(b).Sub(day(a)).Hours() / 24)
}
