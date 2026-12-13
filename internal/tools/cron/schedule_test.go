package cron

import (
	"testing"
	"time"
	_ "time/tzdata" // embed the zone database in the test binary: DST tests must not depend on the host

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseFields(t *testing.T) {
	cases := []struct {
		expr                          string
		minute, hour, dom, month, dow []int
	}{
		{"*/15 * * * *", []int{0, 15, 30, 45}, nil, nil, nil, nil},
		{"0 9-17/4 * * *", []int{0}, []int{9, 13, 17}, nil, nil, nil},
		{"5,10,15 0 1,15 * *", []int{5, 10, 15}, []int{0}, []int{1, 15}, nil, nil},
		{"0 0 * jan,JUL *", []int{0}, []int{0}, nil, []int{1, 7}, nil},
		{"0 0 * feb-apr mon-fri", []int{0}, []int{0}, nil, []int{2, 3, 4}, []int{1, 2, 3, 4, 5}},
		{"0 0 * * 7", []int{0}, []int{0}, nil, nil, []int{0}},         // 7 is Sunday
		{"0 0 * * 5-7", []int{0}, []int{0}, nil, nil, []int{0, 5, 6}}, // Fri, Sat, Sun
		{"0 0 * * SUN", []int{0}, []int{0}, nil, nil, []int{0}},
		{"0-10/5 * * * *", []int{0, 5, 10}, nil, nil, nil, nil},
	}
	for _, c := range cases {
		s, err := Parse(c.expr)
		require.NoError(t, err, c.expr)
		check := func(name string, f field, want []int) {
			if want != nil {
				assert.Equal(t, want, f.values(), "%s: %s", c.expr, name)
			}
		}
		check("minute", s.minute, c.minute)
		check("hour", s.hour, c.hour)
		check("dom", s.dom, c.dom)
		check("month", s.month, c.month)
		check("dow", s.dow, c.dow)
	}
}

func TestParseMacros(t *testing.T) {
	for macro, five := range macros {
		s, err := Parse(macro)
		require.NoError(t, err, macro)
		want := MustParse(five)
		assert.Equal(t, macro, s.Expr)
		assert.Equal(t, want.minute.set, s.minute.set, macro)
		assert.Equal(t, want.hour.set, s.hour.set, macro)
		assert.Equal(t, want.dow.set, s.dow.set, macro)
	}
	s, err := Parse("@reboot")
	require.NoError(t, err)
	assert.True(t, s.Reboot)
	// cron(8) compares macros with strcmp: other spellings are errors.
	for _, bad := range []string{"@REBOOT", "@Reboot", "@DAILY", "@Hourly"} {
		_, err := Parse(bad)
		assert.Error(t, err, bad)
	}
}

func TestParseErrors(t *testing.T) {
	for _, bad := range []string{
		"", "* * * *", "* * * * * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "* * 32 * *",
		"* * * 13 *", "* * * * 8", "5-1 * * * *", "*/0 * * * *", "*/x * * * *", "5/10 * * * *",
		"1,,2 * * * *", "* * * foo *", "@sometimes", "a-b * * * *",
		"+5 * * * *", "*/+2 * * * *", "1-+3 * * * *", " -1 * * * *",
	} {
		_, err := Parse(bad)
		assert.Error(t, err, "%q", bad)
	}
}

// at builds a time in loc for compact tests.
func at(loc *time.Location, y int, mo time.Month, d, h, mi int) time.Time {
	return time.Date(y, mo, d, h, mi, 0, 0, loc)
}

func TestNextBasics(t *testing.T) {
	utc := time.UTC
	from := at(utc, 2026, time.December, 13, 10, 7) // a Sunday
	cases := []struct {
		expr string
		want time.Time
	}{
		{"* * * * *", at(utc, 2026, 12, 13, 10, 8)},
		{"*/15 * * * *", at(utc, 2026, 12, 13, 10, 15)},
		{"0 * * * *", at(utc, 2026, 12, 13, 11, 0)},
		{"30 2 * * *", at(utc, 2026, 12, 14, 2, 30)},
		{"0 2 * * mon", at(utc, 2026, 12, 14, 2, 0)},
		{"0 0 1 * *", at(utc, 2027, 1, 1, 0, 0)},
		{"0 0 1 1 *", at(utc, 2027, 1, 1, 0, 0)},
		{"@weekly", at(utc, 2026, 12, 20, 0, 0)}, // next Sunday midnight
		{"0 12 29 2 *", at(utc, 2028, 2, 29, 12, 0)},
		{"0 9 * * 1-5", at(utc, 2026, 12, 14, 9, 0)},
		// Day of month OR day of week when both are restricted: the 15th
		// (a Tuesday) or any Friday, whichever comes first.
		{"30 4 15 * 5", at(utc, 2026, 12, 15, 4, 30)},
		{"30 4 20 * 5", at(utc, 2026, 12, 18, 4, 30)},
		// "*/2" starts with "*", so both must match (crontab(5) example:
		// "every Sunday that's an uneven date"). Today (the 13th) has
		// passed midnight and the 20th is even, so the 27th.
		{"0 0 */2 * sun", at(utc, 2026, 12, 27, 0, 0)},
	}
	for _, c := range cases {
		got, ok := MustParse(c.expr).Next(from)
		require.True(t, ok, c.expr)
		assert.Equal(t, c.want, got, c.expr)
	}
}

func TestNextNeverAndReboot(t *testing.T) {
	from := at(time.UTC, 2026, 12, 13, 10, 7)
	_, ok := MustParse("0 0 30 2 *").Next(from)
	assert.False(t, ok, "30 February never comes")
	_, ok = MustParse("@reboot").Next(from)
	assert.False(t, ok, "@reboot has no clock time")

	// 2100 is not a leap year: the next 29 February after 2096 is in 2104.
	next, ok := MustParse("0 0 29 2 *").Next(at(time.UTC, 2096, 3, 1, 0, 0))
	require.True(t, ok)
	assert.Equal(t, at(time.UTC, 2104, 2, 29, 0, 0), next)
}

func TestNextIsStrictlyAfter(t *testing.T) {
	from := at(time.UTC, 2026, 12, 13, 2, 30)
	got, ok := MustParse("30 2 * * *").Next(from)
	require.True(t, ok)
	assert.Equal(t, at(time.UTC, 2026, 12, 14, 2, 30), got)
	// Seconds are ignored: 02:29:59 still runs at 02:30.
	got, _ = MustParse("30 2 * * *").Next(from.Add(-time.Second))
	assert.Equal(t, from, got)
}

func berlin(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Berlin")
	require.NoError(t, err)
	return loc
}

// Daylight saving time, cron(8) "Daylight Saving Time": one test per rule.
// Berlin, 29 March 2026: at 02:00 CET the clock jumps to 03:00 CEST.
// Berlin, 25 October 2026: at 03:00 CEST the clock goes back to 02:00 CET.

func TestDSTSpringForwardFixedJobRunsAfterTheChange(t *testing.T) {
	loc := berlin(t)
	got, ok := MustParse("30 2 * * *").Next(at(loc, 2026, 3, 29, 0, 0))
	require.True(t, ok)
	// 02:30 never happens that night; the job runs right after the change.
	assert.Equal(t, time.Date(2026, 3, 29, 1, 0, 0, 0, time.UTC), got.UTC())
	assert.Equal(t, "03:00 CEST", got.Format("15:04 MST"))

	// The day after is normal again.
	got, _ = MustParse("30 2 * * *").Next(got)
	assert.Equal(t, at(loc, 2026, 3, 30, 2, 30), got)
}

func TestDSTSpringForwardWildcardJobSkipsTheHour(t *testing.T) {
	loc := berlin(t)
	// "*" in the hour field: plain wall clock, so 02:10 does not exist.
	got, ok := MustParse("10 * * * *").Next(at(loc, 2026, 3, 29, 1, 30))
	require.True(t, ok)
	assert.Equal(t, "2026-03-29 03:10 CEST", got.Format("2006-01-02 15:04 MST"))

	// @hourly is a wildcard job too (cron(8)).
	got, _ = MustParse("@hourly").Next(at(loc, 2026, 3, 29, 1, 30))
	assert.Equal(t, "2026-03-29 03:00 CEST", got.Format("2006-01-02 15:04 MST"))

	// Steps written with "*" count as wildcards.
	got, _ = MustParse("*/20 * * * *").Next(at(loc, 2026, 3, 29, 1, 45))
	assert.Equal(t, "2026-03-29 03:00 CEST", got.Format("2006-01-02 15:04 MST"))
}

func TestDSTFallBackFixedJobRunsOnce(t *testing.T) {
	loc := berlin(t)
	s := MustParse("30 2 * * *")
	first, ok := s.Next(at(loc, 2026, 10, 25, 0, 0))
	require.True(t, ok)
	assert.Equal(t, "02:30 CEST", first.Format("15:04 MST"))

	// The repeated 02:30 (CET) is skipped: next is the following night.
	next, _ := s.Next(first)
	assert.Equal(t, "2026-10-26 02:30 CET", next.Format("2006-01-02 15:04 MST"))
}

func TestDSTFallBackWildcardJobRunsTwice(t *testing.T) {
	loc := berlin(t)
	s := MustParse("30 * * * *")
	// 02:00 CEST as an instant: time.Date may pick either 02:00 that night.
	first, _ := s.Next(time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC).In(loc))
	assert.Equal(t, "02:30 CEST", first.Format("15:04 MST"))
	second, _ := s.Next(first)
	assert.Equal(t, "02:30 CET", second.Format("15:04 MST"))
	assert.Equal(t, time.Hour, second.Sub(first))

	// After 02:45 CEST, the next half hour is the repeated 02:00 CET, which
	// on the wall clock is earlier than 02:45 but comes later in real time.
	got, _ := MustParse("*/30 * * * *").Next(time.Date(2026, 10, 25, 0, 45, 0, 0, time.UTC).In(loc))
	assert.Equal(t, "02:00 CET", got.Format("15:04 MST"))
}

func TestDSTMidnightChange(t *testing.T) {
	// São Paulo, 4 November 2018: at 00:00 the clock jumped to 01:00, so
	// "midnight" did not exist. @daily is a fixed-time job: runs at 01:00.
	loc, err := time.LoadLocation("America/Sao_Paulo")
	require.NoError(t, err)
	got, ok := MustParse("@daily").Next(at(loc, 2018, 11, 3, 12, 0))
	require.True(t, ok)
	assert.Equal(t, "2018-11-04 01:00", got.Format("2006-01-02 15:04"))
}

func TestBigClockChangeIsACorrection(t *testing.T) {
	// Samoa skipped 30 December 2011 entirely (a 24-hour jump). Changes
	// over 3 hours are corrections: the skipped job is not run.
	loc, err := time.LoadLocation("Pacific/Apia")
	require.NoError(t, err)
	got, ok := MustParse("0 12 * * *").Next(at(loc, 2011, 12, 29, 13, 0))
	require.True(t, ok)
	assert.Equal(t, "2011-12-31 12:00", got.Format("2006-01-02 15:04"))
}

func TestFixedTime(t *testing.T) {
	assert.True(t, MustParse("30 2 * * *").fixedTime())
	assert.True(t, MustParse("0-59/5 1 * * *").fixedTime(), "no * at the start")
	assert.True(t, MustParse("@daily").fixedTime())
	assert.False(t, MustParse("@hourly").fixedTime())
	assert.False(t, MustParse("*/5 2 * * *").fixedTime())
	assert.False(t, MustParse("0 * * * *").fixedTime())
}

func TestDescribe(t *testing.T) {
	cases := map[string]string{
		"* * * * *":         "Every minute",
		"*/5 * * * *":       "Every 5 minutes",
		"*/7 * * * *":       "*/7 * * * *", // uneven: resets each hour, not "every 7 minutes"
		"17 * * * *":        "Every hour at :17",
		"0,30 * * * *":      "Every hour at :00 and :30",
		"0 */2 * * *":       "Every 2 hours at :00",
		"0 2 * * *":         "Every day at 02:00",
		"0 2 * * 1":         "Every Monday at 02:00",
		"25 6,18 * * *":     "Every day at 06:25 and 18:25",
		"0 9 * * 1-5":       "Every weekday at 09:00",
		"0 9 * * 1,3,5":     "Every Monday, Wednesday and Friday at 09:00",
		"0 9 * * 2-4":       "Tuesday to Thursday at 09:00",
		"0 10 * * 0,6":      "Every weekend day at 10:00",
		"52 6 1 * *":        "On day 1 of the month at 06:52",
		"0 0 1,15 * *":      "On days 1 and 15 of the month at 00:00",
		"0 0 1 1 *":         "Every year on January 1 at 00:00",
		"30 4 1,15 * 5":     "Every Friday and on days 1 and 15 of the month at 04:30",
		"0 0 * 1,7 *":       "Every day in January and July at 00:00",
		"*/10 * * * 1":      "Every 10 minutes, every Monday",
		"0 0 */2 * sun":     "0 0 */2 * sun",
		"1,2,3 4,5,6 * * *": "1,2,3 4,5,6 * * *", // 9 times: too many to list
		"@reboot":           "At boot",
		"5-55/10 * * * *":   "Every 10 minutes from :05 to :55",
		"30 7-23 * * *":     "At :30 past every hour from 07 to 23",
		"30 7-23 * * 1-5":   "At :30 past every hour from 07 to 23, every weekday",
		"0 8-20/4 * * *":    "Every day at 08:00, 12:00, 16:00 and 20:00",
		"0 0-21/3 * * *":    "Every 3 hours from 00:00 to 21:00",
		"*/15 9-17 * * *":   "Every 15 minutes from 09:00 to 17:45",
		"* 9-17 * * *":      "Every minute from 09:00 to 17:59",
		"0 9,10,11 * * *":   "Every day at 09:00, 10:00 and 11:00",
		"1-3 4-6 * * *":     "1-3 4-6 * * *", // not every minute: as written
		"@daily":            "Every day at 00:00",
		"@weekly":           "Every Sunday at 00:00",
		"@monthly":          "On day 1 of the month at 00:00",
		"@yearly":           "Every year on January 1 at 00:00",
		"@hourly":           "Every hour at :00",
		// Neither day field starts with "*" and one covers every day:
		// cron runs when either matches, so these are daily.
		"0 2 1-31 * mon": "Every day at 02:00",
		"0 2 1 * 0-6":    "Every day at 02:00",
		"0 2 15 * 1-7":   "Every day at 02:00",
		"0 2 1-31 6 mon": "Every day in June at 02:00",
		"0 2 */1 * mon":  "Every Monday at 02:00", // "*/1" starts with "*": both must match
	}
	for expr, want := range cases {
		assert.Equal(t, want, MustParse(expr).Describe(), expr)
	}
}

// Describe and Next agree: "0 2 1-31 * mon" runs every day.
func TestDailyByORRuleRunsEveryDay(t *testing.T) {
	s := MustParse("0 2 1-31 * mon")
	from := at(time.UTC, 2026, 12, 15, 3, 0) // a Tuesday
	next, ok := s.Next(from)
	require.True(t, ok)
	assert.Equal(t, at(time.UTC, 2026, 12, 16, 2, 0), next, "Wednesday, not the next Monday")
}
