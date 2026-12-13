// Package cron reads cron schedules the way Debian's and Ubuntu's cron
// (vixie cron 3.0pl1) does, computes the next run and describes a schedule
// in plain English.
//
// The rules follow crontab(5) and cron(8) of cron 3.0pl1 as shipped on
// Debian 12, Ubuntu 22.04 and 24.04:
//
//   - Five fields: minute, hour, day of month, month, day of week. Lists
//     (1,5), ranges (1-5), steps (*/15, 1-30/5), and three-letter month and
//     day names. Day of week 0 and 7 are both Sunday.
//   - Day of month and day of week: if neither field starts with "*", a day
//     matches when EITHER matches; otherwise BOTH must match. So "*/2" still
//     counts as "*" (crontab(5): "0 0 */2 * sun" runs on Sundays with an odd
//     date).
//   - Daylight saving time, cron(8): a job at a fixed time (no "*" at the
//     start of the minute or hour field, not @hourly) whose time was skipped
//     runs right after the change, and does not run again in a repeated
//     hour. Wildcard jobs simply follow the wall clock. Changes of more than
//     3 hours are clock corrections: the new time is used as is.
//   - CRON_TZ is not supported by this cron; callers warn about it.
package cron

import (
	"fmt"
	"math/bits"
	"strconv"
	"strings"
)

// Schedule is a parsed cron schedule.
type Schedule struct {
	Expr   string // as written, e.g. "*/5 * * * *" or "@daily"
	Reboot bool   // @reboot: runs once at boot, never on a clock

	minute, hour, dom, month, dow field
}

// field is the set of allowed values of one cron field.
type field struct {
	set  uint64 // bit n set = value n allowed
	star bool   // the field starts with "*" (vixie's *_STAR flags)
	text string // the field as written, for Describe
}

func (f field) has(n int) bool { return f.set&(1<<uint(n)) != 0 } //nolint:gosec // n is 0-63

// values returns the allowed values in ascending order.
func (f field) values() []int {
	var out []int
	for s := f.set; s != 0; s &= s - 1 {
		out = append(out, bits.TrailingZeros64(s))
	}
	return out
}

// fieldSpec describes one of the five fields.
type fieldSpec struct {
	name     string
	min, max int
	names    []string // index + min = value
}

var (
	minuteSpec = fieldSpec{name: "minute", min: 0, max: 59}
	hourSpec   = fieldSpec{name: "hour", min: 0, max: 23}
	domSpec    = fieldSpec{name: "day of month", min: 1, max: 31}
	monthSpec  = fieldSpec{name: "month", min: 1, max: 12,
		names: []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}}
	// Day of week accepts 7 for Sunday; Parse folds it into 0.
	dowSpec = fieldSpec{name: "day of week", min: 0, max: 7,
		names: []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}}
)

// macros are the @-shortcuts from crontab(5).
var macros = map[string]string{
	"@yearly":   "0 0 1 1 *",
	"@annually": "0 0 1 1 *",
	"@monthly":  "0 0 1 * *",
	"@weekly":   "0 0 * * 0",
	"@daily":    "0 0 * * *",
	"@midnight": "0 0 * * *",
	"@hourly":   "0 * * * *",
}

// Parse parses a five-field schedule or an @-macro.
func Parse(expr string) (Schedule, error) {
	expr = strings.TrimSpace(expr)
	s := Schedule{Expr: expr}
	if strings.HasPrefix(expr, "@") {
		// Case matters: cron(8) compares the macros with strcmp, so
		// "@DAILY" is an error there, and here too.
		if expr == "@reboot" {
			s.Reboot = true
			return s, nil
		}
		five, ok := macros[expr]
		if !ok {
			return s, fmt.Errorf("unknown schedule %q", expr)
		}
		parsed, err := Parse(five)
		parsed.Expr = expr
		return parsed, err
	}

	parts := strings.Fields(expr)
	if len(parts) != 5 {
		return s, fmt.Errorf("schedule %q: want 5 fields (minute hour day-of-month month day-of-week), got %d", expr, len(parts))
	}
	specs := []fieldSpec{minuteSpec, hourSpec, domSpec, monthSpec, dowSpec}
	targets := []*field{&s.minute, &s.hour, &s.dom, &s.month, &s.dow}
	for i, part := range parts {
		f, err := parseField(part, specs[i])
		if err != nil {
			return s, fmt.Errorf("schedule %q: %w", expr, err)
		}
		*targets[i] = f
	}
	if s.dow.has(7) { // 7 is another name for Sunday
		s.dow.set = s.dow.set&^(1<<7) | 1
	}
	return s, nil
}

// MustParse is Parse for tests and constants; it panics on error.
func MustParse(expr string) Schedule {
	s, err := Parse(expr)
	if err != nil {
		panic(err)
	}
	return s
}

// parseField parses one comma-separated field.
func parseField(text string, spec fieldSpec) (field, error) {
	f := field{text: text, star: strings.HasPrefix(text, "*")}
	for _, item := range strings.Split(text, ",") {
		if item == "" {
			return f, fmt.Errorf("%s %q: empty list item", spec.name, text)
		}
		rangePart, stepPart, hasStep := strings.Cut(item, "/")
		step := 1
		if hasStep {
			n, err := digits(stepPart)
			if err != nil || n < 1 {
				return f, fmt.Errorf("%s %q: invalid step %q", spec.name, text, stepPart)
			}
			step = n
		}
		var lo, hi int
		switch {
		case rangePart == "*":
			lo, hi = spec.min, spec.max
		case strings.Contains(rangePart, "-"):
			a, b, _ := strings.Cut(rangePart, "-")
			var err error
			if lo, err = spec.value(a); err != nil {
				return f, err
			}
			if hi, err = spec.value(b); err != nil {
				return f, err
			}
			if lo > hi {
				return f, fmt.Errorf("%s %q: range %d-%d goes backwards", spec.name, text, lo, hi)
			}
		default:
			if hasStep {
				// "5/10": vixie cron would quietly read it as just 5;
				// other crons as 5-59/10. Too ambiguous to guess.
				return f, fmt.Errorf("%s %q: a step needs a range or * before it", spec.name, text)
			}
			v, err := spec.value(rangePart)
			if err != nil {
				return f, err
			}
			lo, hi = v, v
		}
		for v := lo; v <= hi; v += step {
			f.set |= 1 << uint(v) //nolint:gosec // v is 0-59
		}
	}
	return f, nil
}

// value parses a number or a name within the field's bounds.
func (spec fieldSpec) value(s string) (int, error) {
	for i, n := range spec.names {
		if strings.EqualFold(s, n) {
			return spec.min + i, nil
		}
	}
	v, err := digits(s)
	if err != nil {
		return 0, fmt.Errorf("%s: %q is not a number or name", spec.name, s)
	}
	if v < spec.min || v > spec.max {
		return 0, fmt.Errorf("%s: %d is out of range %d-%d", spec.name, v, spec.min, spec.max)
	}
	return v, nil
}

// digits parses a plain decimal number. strconv.Atoi also accepts a sign
// ("+5"), which cron does not.
func digits(s string) (int, error) {
	if s == "" || strings.TrimLeft(s, "0123456789") != "" {
		return 0, fmt.Errorf("%q is not a number", s)
	}
	return strconv.Atoi(s)
}

// fixedTime reports whether DST adjustments apply (cron(8)): the minute and
// hour fields must not start with "*". @hourly expands to "0 * * * *", so
// its hour field is a star and it is a wildcard job, as cron(8) says.
func (s Schedule) fixedTime() bool {
	return !s.minute.star && !s.hour.star
}
