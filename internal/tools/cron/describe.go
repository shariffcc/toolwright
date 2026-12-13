package cron

import (
	"fmt"
	"strings"
	"time"
)

// Describe returns the schedule in plain English, e.g. "Every 5 minutes",
// "Every Monday at 02:00" or "On day 1 of the month at 06:52". Schedules
// too irregular to say simply come back as the expression itself.
func (s Schedule) Describe() string {
	if s.Reboot {
		return "At boot"
	}
	days, ok := s.describeDays()
	if !ok {
		return s.Expr
	}
	if freq, ok := s.describeFrequency(); ok {
		if days == "" {
			return freq
		}
		return freq + ", " + days
	}
	if times, ok := s.describeTimes(); ok {
		if days == "" {
			days = "every day"
		}
		return capitalize(days) + " at " + times
	}
	return s.Expr
}

// describeFrequency handles schedules that repeat within a day.
func (s Schedule) describeFrequency() (string, bool) {
	minuteAll := s.minute.set == fullSet(minuteSpec)
	hourAll := s.hour.set == fullSet(hourSpec)
	switch {
	case minuteAll && hourAll:
		return "Every minute", true
	case hourAll:
		if n, ok := everyN(s.minute, minuteSpec); ok {
			return fmt.Sprintf("Every %d minutes", n), true
		}
		// A "*/n" that does not divide the hour stays as written (everyN).
		if from, to, step, ok := progression(s.minute.values()); ok && !s.minute.star && step > 1 && len(s.minute.values()) > 2 {
			// "5-55/10": evenly spaced, but not from :00 to the end of the hour.
			return fmt.Sprintf("Every %d minutes from :%02d to :%02d", step, from, to), true
		}
		if len(s.minute.values()) > 4 {
			return "", false // e.g. */7: 9 irregular minutes
		}
		return "Every hour at " + joinWords(mapInts(s.minute.values(), func(m int) string { return fmt.Sprintf(":%02d", m) })), true
	}
	minutes, hours := s.minute.values(), s.hour.values()
	if n, ok := everyN(s.hour, hourSpec); ok && len(minutes) == 1 {
		return fmt.Sprintf("Every %d hours at :%02d", n, minutes[0]), true
	}
	hFrom, hTo, hStep, hOK := progression(hours)
	if !hOK || len(hours)*len(minutes) <= 6 {
		return "", false // not a range, or few times: describeTimes lists them
	}
	if len(minutes) == 1 {
		if hStep == 1 { // "30 7-23"
			return fmt.Sprintf("At :%02d past every hour from %02d to %02d", minutes[0], hFrom, hTo), true
		}
		return fmt.Sprintf("Every %d hours from %02d:%02d to %02d:%02d", hStep, hFrom, minutes[0], hTo, minutes[0]), true
	}
	// Several times an hour within an hour range: "*/15 9-17".
	// Only when the spacing also holds across the hour ("*/15": :45 to the
	// next :00 is 15 minutes); "1,2,3" is not "every minute".
	if mFrom, mTo, mStep, ok := progression(minutes); ok && hStep == 1 && len(minutes) > 2 && 60-mTo+mFrom == mStep {
		freq := "Every minute"
		if mStep > 1 {
			freq = fmt.Sprintf("Every %d minutes", mStep)
		}
		return fmt.Sprintf("%s from %02d:%02d to %02d:%02d", freq, hFrom, mFrom, hTo, mTo), true
	}
	return "", false
}

// progression reports whether vals (ascending) are evenly spaced, with the
// first, last and spacing. A single value is not a progression.
func progression(vals []int) (from, to, step int, ok bool) {
	if len(vals) < 2 {
		return 0, 0, 0, false
	}
	step = vals[1] - vals[0]
	for i := 2; i < len(vals); i++ {
		if vals[i]-vals[i-1] != step {
			return 0, 0, 0, false
		}
	}
	return vals[0], vals[len(vals)-1], step, true
}

// describeTimes lists the times of day, e.g. "06:25 and 18:25".
func (s Schedule) describeTimes() (string, bool) {
	hours, minutes := s.hour.values(), s.minute.values()
	if len(hours)*len(minutes) > 6 {
		return "", false // too many to list readably
	}
	var times []string
	for _, h := range hours {
		for _, m := range minutes {
			times = append(times, fmt.Sprintf("%02d:%02d", h, m))
		}
	}
	return joinWords(times), true
}

var weekdayNames = []string{"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"}

// describeDays describes the day and month fields; "" means every day.
// ok is false when the days are too irregular to say simply.
func (s Schedule) describeDays() (string, bool) {
	var parts []string
	domAll := s.dom.set == fullSet(domSpec)
	dowAll := s.dow.set&0x7f == 0x7f
	monthAll := s.month.set == fullSet(monthSpec)
	// Neither day field starts with "*": cron runs when either matches, so
	// one that covers every day (1-31, 0-6, 1-7) makes the job daily, e.g.
	// "0 2 1-31 * mon" runs every day, not only on Mondays.
	if !s.dom.star && !s.dow.star && (domAll || dowAll) {
		domAll, dowAll = true, true
	}

	// "On January 1" reads better than "on day 1 of the month in January".
	if !domAll && dowAll && !monthAll && len(s.dom.values()) == 1 && len(s.month.values()) == 1 {
		return fmt.Sprintf("every year on %s %d", time.Month(s.month.values()[0]), s.dom.values()[0]), true
	}
	if len(s.dom.values()) > 4 && !domAll {
		return "", false // e.g. */2: "days 1, 3, 5, … of the month" helps nobody
	}
	if !dowAll {
		parts = append(parts, describeWeekdays(s.dow.values()))
	}
	if !domAll {
		days := mapInts(s.dom.values(), func(d int) string { return fmt.Sprint(d) })
		word := "day"
		if len(days) > 1 {
			word = "days"
		}
		parts = append(parts, fmt.Sprintf("on %s %s of the month", word, joinWords(days)))
	}
	// Both restricted: cron runs on either (see Parse). When one is a "*"
	// field (e.g. */2) both must match.
	joiner := " and "
	if !domAll && !dowAll && (s.dom.star || s.dow.star) {
		joiner = " if also "
	}
	out := strings.Join(parts, joiner)
	if !monthAll {
		months := mapInts(s.month.values(), func(m int) string { return time.Month(m).String() })
		if out == "" {
			out = "every day"
		}
		out += " in " + joinWords(months)
	}
	return out, true
}

// describeWeekdays turns day-of-week values into "every Monday",
// "every weekday", "every Monday and Friday" or "Monday to Thursday".
func describeWeekdays(days []int) string {
	if len(days) == 5 && days[0] == 1 && days[4] == 5 {
		return "every weekday"
	}
	if len(days) == 2 && days[0] == 0 && days[1] == 6 {
		return "every weekend day"
	}
	if len(days) >= 3 && days[len(days)-1]-days[0] == len(days)-1 {
		return fmt.Sprintf("%s to %s", weekdayNames[days[0]], weekdayNames[days[len(days)-1]])
	}
	return "every " + joinWords(mapInts(days, func(d int) string { return weekdayNames[d] }))
}

// everyN reports whether f is exactly "every n values from the minimum",
// written with a star ("*/15") and n > 1.
func everyN(f field, spec fieldSpec) (int, bool) {
	_, step, ok := strings.Cut(f.text, "/")
	if !f.star || !ok || strings.Contains(f.text, ",") {
		return 0, false
	}
	var n int
	if _, err := fmt.Sscanf(step, "%d", &n); err != nil || n < 2 {
		return 0, false
	}
	return n, (spec.max-spec.min+1)%n == 0
}

func fullSet(spec fieldSpec) uint64 {
	var set uint64
	for v := spec.min; v <= spec.max; v++ {
		set |= 1 << uint(v) //nolint:gosec // v is 0-59
	}
	return set
}

func mapInts(vals []int, f func(int) string) []string {
	out := make([]string, len(vals))
	for i, v := range vals {
		out[i] = f(v)
	}
	return out
}

// joinWords joins "a", "a and b", "a, b and c".
func joinWords(words []string) string {
	switch len(words) {
	case 0:
		return ""
	case 1:
		return words[0]
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
