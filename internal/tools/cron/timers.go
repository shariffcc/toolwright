package cron

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/shariffcc/toolwright/internal/systemd"
)

// Timers is the part of systemd.Client the timer listing uses.
type Timers interface {
	ListTimers(ctx context.Context) ([]systemd.Timer, error)
	ShowMany(ctx context.Context, units []string, props ...string) ([]systemd.Properties, error)
}

// timers lists systemd timers. The next run comes from list-timers: it is
// systemd's own answer, including RandomizedDelaySec (apt-daily.timer says
// 06,18:00 but runs at a random time within 12 hours). The schedule text
// comes from `systemctl show`, which list-timers lacks.
func (c *collector) timers(ctx context.Context, t Timers, user, suffix string) {
	label := "system timers"
	if user != "" {
		label = "user timers"
	}
	list, err := t.ListTimers(ctx)
	if systemd.IsUnavailable(err) {
		if user == "" { // one warning is enough; user timers need systemd too
			c.warn("%s skipped: %v", label, err)
		}
		return
	}
	if err != nil {
		c.warn("%s skipped: %v", label, err)
		return
	}
	if len(list) == 0 {
		return
	}
	names := make([]string, 0, len(list))
	for _, tm := range list {
		names = append(names, tm.Unit)
	}
	props, err := t.ShowMany(ctx, names, "TimersCalendar", "TimersMonotonic")
	if err != nil {
		c.warn("%s: reading schedules: %v", label, err)
		props = nil // still list them, without schedule text
	}
	byUnit := make(map[string]systemd.Properties, len(props))
	for _, p := range props {
		byUnit[p["Id"]] = p
	}
	for _, tm := range list {
		sched, expr := describeTimer(byUnit[tm.Unit])
		next := tm.Next
		if !next.IsZero() {
			next = next.In(c.now.Location())
		}
		c.jobs = append(c.jobs, Job{
			Schedule: sched, Expression: expr, Next: next, Command: tm.Activates,
			User: user, Source: tm.Unit + suffix, Kind: KindTimer, file: tm.Unit + suffix,
		})
	}
}

// timerSpec matches one TimersCalendar or TimersMonotonic value:
// "{ OnCalendar=*-*-* 06:00:00 ; next_elapse=... }".
var timerSpec = regexp.MustCompile(`^\{\s*(\w+)=(.*?)\s*;`)

// describeTimer turns a timer's schedules into plain English and the
// expression as systemd normalized it, e.g. "OnCalendar=Mon *-*-* 00:00:00".
func describeTimer(p systemd.Properties) (schedule, expr string) {
	var says, raw []string
	for _, key := range []string{"TimersCalendar", "TimersMonotonic"} {
		for _, v := range p.Values(key) {
			m := timerSpec.FindStringSubmatch(v)
			if m == nil {
				continue
			}
			raw = append(raw, m[1]+"="+m[2])
			says = append(says, describeTrigger(m[1], m[2]))
		}
	}
	if len(raw) == 0 {
		return "-", ""
	}
	return capitalize(strings.Join(says, "; ")), strings.Join(raw, "; ")
}

// monotonicWords say when a monotonic trigger counts from (systemd.timer(5)).
var monotonicWords = map[string]string{
	"OnActiveUSec":       "after the timer started",
	"OnBootUSec":         "after boot",
	"OnStartupUSec":      "after systemd started",
	"OnUnitActiveUSec":   "after the last run started",
	"OnUnitInactiveUSec": "after the last run finished",
}

func describeTrigger(kind, value string) string {
	if kind == "OnCalendar" {
		return describeCalendar(value)
	}
	if words, ok := monotonicWords[kind]; ok {
		return value + " " + words
	}
	return kind + "=" + value
}

// calendarRe matches the normalized OnCalendar forms that systemd writes
// for daily, weekly and monthly timers and the like:
// "[Dow ]*-*-DD HH:MM:SS".
var calendarRe = regexp.MustCompile(`^(?:([A-Z][a-z]{2}) )?\*-\*-(\*|\d{2}) ([\d,]+):(\d{2}):00$`)

var weekdays = map[string]string{
	"Mon": "Monday", "Tue": "Tuesday", "Wed": "Wednesday", "Thu": "Thursday",
	"Fri": "Friday", "Sat": "Saturday", "Sun": "Sunday",
}

// describeCalendar says common OnCalendar expressions in plain English, in
// the same words as Describe; others come back as written.
func describeCalendar(expr string) string {
	m := calendarRe.FindStringSubmatch(expr)
	if m == nil {
		return expr
	}
	dow, dom, hours, minute := m[1], m[2], strings.Split(m[3], ","), m[4]
	times := make([]string, 0, len(hours))
	for _, h := range hours {
		times = append(times, h+":"+minute)
	}
	at := " at " + joinWords(times)
	switch {
	case dow != "" && dom == "*":
		if day, ok := weekdays[dow]; ok {
			return "every " + day + at
		}
	case dow == "" && dom == "*":
		return "every day" + at
	case dow == "":
		return fmt.Sprintf("on day %s of the month%s", strings.TrimLeft(dom, "0"), at)
	}
	return expr
}
