package logs

import (
	"regexp"
	"strings"
	"sync"
	"time"
)

// A file's lines are dated by the first timestamp found near the start of
// the line, in one of these common formats:
//
//	2026-12-13T13:17:43.123+01:00   RFC 3339 / ISO 8601 (also with a space, a comma, "Z", "+0100" or no zone)
//	2026/12/13 13:17:43             Go's log package, nginx error.log
//	Dec 13 13:17:43                 syslog (no year: this year, or last year if that is in the future)
//	[13/Dec/2026:13:17:43 +0000]    nginx and Apache access logs (anywhere in the first 80 bytes)
//
// A leading "[" is skipped. Times without a zone are local time.

// timestampSearch is how far into a line a timestamp may start: access logs
// put the client address and user first.
const timestampSearch = 80

type tsFormat struct {
	re      *regexp.Regexp
	layouts []string
}

// tsFormats are compiled on first use (sync.OnceValue), not when tw starts.
var tsFormats = sync.OnceValue(func() []tsFormat {
	return []tsFormat{
		{
			re: regexp.MustCompile(`^\[?(\d{4}-\d\d-\d\d[T ]\d\d:\d\d:\d\d(?:[.,]\d+)?(?:Z|[+-]\d\d:?\d\d)?)`),
			layouts: []string{
				"2006-01-02T15:04:05Z07:00", "2006-01-02T15:04:05Z0700", "2006-01-02T15:04:05",
			},
		},
		{
			re:      regexp.MustCompile(`^\[?(\d{4}/\d\d/\d\d \d\d:\d\d:\d\d(?:\.\d+)?)`),
			layouts: []string{"2006/01/02 15:04:05"},
		},
		{
			re:      regexp.MustCompile(`^\[?((?:Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec) [ \d]\d \d\d:\d\d:\d\d)`),
			layouts: []string{time.Stamp},
		},
		{
			re:      regexp.MustCompile(`\[(\d\d/(?:Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec)/\d{4}:\d\d:\d\d:\d\d [+-]\d{4})\]`),
			layouts: []string{"02/Jan/2006:15:04:05 -0700"},
		},
	}
})

// ParseTimestamp finds the time a log line was written. now dates syslog
// lines, which have no year; loc is the zone of times written without one.
func ParseTimestamp(line string, now time.Time, loc *time.Location) (time.Time, bool) {
	head := line
	if len(head) > timestampSearch {
		head = head[:timestampSearch]
	}
	for _, f := range tsFormats() {
		m := f.re.FindStringSubmatch(head)
		if m == nil {
			continue
		}
		// Go's layouts read fractions after "." only, and a "T" or a
		// space must match the layout: normalize both.
		s := strings.Replace(m[1], ",", ".", 1)
		if len(s) > 10 && s[10] == ' ' && s[4] == '-' {
			s = s[:10] + "T" + s[11:]
		}
		for _, layout := range f.layouts {
			t, err := time.ParseInLocation(layout, s, loc)
			if err != nil {
				continue
			}
			if layout == time.Stamp {
				t = t.AddDate(now.Year(), 0, 0) // Stamp parses as year 0
				if t.After(now.Add(24 * time.Hour)) {
					t = t.AddDate(-1, 0, 0)
				}
			}
			return t, true
		}
	}
	return time.Time{}, false
}

// Priorities, as journald numbers them (syslog(3)).
const (
	PrioEmerg = iota
	PrioAlert
	PrioCrit
	PrioErr
	PrioWarning
	PrioNotice
	PrioInfo
	PrioDebug
)

// levelNames maps priority numbers to the names journalctl uses.
var levelNames = []string{"emerg", "alert", "crit", "err", "warning", "notice", "info", "debug"}

// LevelName returns the name of a priority, or "" when it is unknown.
func LevelName(p int) string {
	if p < 0 || p >= len(levelNames) {
		return ""
	}
	return levelNames[p]
}

// ParseLevel reads a --level value: a journalctl priority name (or the
// common spellings "error", "warn", "critical", "fatal") or number.
func ParseLevel(s string) (int, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "0", "emerg", "emergency", "panic":
		return PrioEmerg, true
	case "1", "alert":
		return PrioAlert, true
	case "2", "crit", "critical", "fatal":
		return PrioCrit, true
	case "3", "err", "error":
		return PrioErr, true
	case "4", "warning", "warn":
		return PrioWarning, true
	case "5", "notice":
		return PrioNotice, true
	case "6", "info":
		return PrioInfo, true
	case "7", "debug":
		return PrioDebug, true
	}
	return 0, false
}

// levelWords is the keyword heuristic for files, which have no priority:
// a whole word, any case. "error" in "errors=0" or "no errors" does not
// count; "level=error" and "[ERROR]" do.
var levelWords = sync.OnceValue(func() []struct {
	re   *regexp.Regexp
	prio int
} {
	return []struct {
		re   *regexp.Regexp
		prio int
	}{
		{regexp.MustCompile(`(?i)\b(?:emerg|emergency|alert|crit|critical|fatal|panic)\b`), PrioCrit},
		{regexp.MustCompile(`(?i)\b(?:err|error)\b`), PrioErr},
		{regexp.MustCompile(`(?i)\b(?:warn|warning)\b`), PrioWarning},
	}
})

// GuessLevel applies the keyword heuristic to a file's line: crit for
// emerg/alert/crit/critical/fatal/panic, err for err/error, warning for
// warn/warning, -1 (unknown) otherwise.
func GuessLevel(line string) int {
	for _, w := range levelWords() {
		if w.re.MatchString(line) {
			return w.prio
		}
	}
	return -1
}
