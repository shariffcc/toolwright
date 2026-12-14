package ssh

import (
	"cmp"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Login statuses.
const (
	LoginsOK          = "ok"
	LoginsBlocked     = "blocked"     // no permission to read the logs
	LoginsUnavailable = "unavailable" // no journal and no auth.log
)

// Logins counts failed SSH logins in a time window.
type Logins struct {
	Status    string    `json:"status"`           // ok, blocked or unavailable
	Source    string    `json:"source,omitempty"` // "journal" or the auth.log path
	Hint      string    `json:"hint,omitempty"`   // why blocked/unavailable, and the fix
	Since     time.Time `json:"since"`
	Total     int       `json:"total"`
	ByAddress []Count   `json:"by_address"`
	ByUser    []Count   `json:"by_user"`
}

// Count is how many failed logins one address or user name had.
type Count struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// Failure is one failed login found in a log line.
type Failure struct {
	PID     int
	User    string
	Address string
	Invalid bool // "Invalid user ..." (no password tried yet)
}

// failureRegexps match the lines PLAN.md §5.4 counts. They are compiled on
// first use (sync.OnceValue), not when tw starts: most commands never need them.
//
// The user name is chosen by whoever connects and may contain spaces or
// " from <addr>", so the patterns are anchored at the end of the line:
// the greedy (.*) takes everything up to the last " from <addr> port N",
// which is the part sshd itself writes.
var failureRegexps = sync.OnceValue(func() [2]*regexp.Regexp {
	return [2]*regexp.Regexp{
		// "Failed password for tester from 127.0.0.1 port 41408 ssh2"
		// "Failed publickey for invalid user bob from 10.0.0.5 port 22 ssh2: ED25519 SHA256:..."
		regexp.MustCompile(`^Failed (?:password|publickey) for (?:invalid user )?(.*) from (\S+) port \d+ ssh2(?:: [A-Z0-9-]+ SHA256:[A-Za-z0-9+/=]+)?$`),
		// "Invalid user nosuchuser from 127.0.0.1 port 43670", optionally " [preauth]"
		regexp.MustCompile(`^Invalid user (.*) from (\S+) port \d+(?: \[preauth\])?$`),
	}
})

// ParseFailure reads one sshd message (without the syslog prefix).
func ParseFailure(msg string) (Failure, bool) {
	re := failureRegexps()
	if m := re[0].FindStringSubmatch(msg); m != nil {
		return Failure{User: m[1], Address: m[2]}, true
	}
	if m := re[1].FindStringSubmatch(msg); m != nil {
		return Failure{User: m[1], Address: m[2], Invalid: true}, true
	}
	return Failure{}, false
}

// CountFailures turns failures into totals. sshd logs an unknown user twice
// for one attempt ("Invalid user x from ..." when the connection starts,
// then "Failed password for invalid user x from ..."), so per sshd process
// (PID) an "Invalid user" line counts only when no "Failed" line follows
// it. Each "Failed" line counts: three wrong passwords are three failures.
func CountFailures(fails []Failure) (total int, byAddr, byUser []Count) {
	failedPIDs := map[int]bool{}
	for _, f := range fails {
		if !f.Invalid && f.PID > 0 {
			failedPIDs[f.PID] = true
		}
	}
	addrs, users := map[string]int{}, map[string]int{}
	for _, f := range fails {
		if f.Invalid && f.PID > 0 && failedPIDs[f.PID] {
			continue
		}
		total++
		addrs[f.Address]++
		users[f.User]++
	}
	return total, sortedCounts(addrs), sortedCounts(users)
}

// sortedCounts orders by count (highest first), then name.
func sortedCounts(m map[string]int) []Count {
	out := make([]Count, 0, len(m))
	for name, n := range m {
		out = append(out, Count{Name: name, Count: n})
	}
	slices.SortFunc(out, func(a, b Count) int {
		if c := cmp.Compare(b.Count, a.Count); c != 0 {
			return c
		}
		return cmp.Compare(a.Name, b.Name)
	})
	return out
}

// ParseAuthLog reads sshd failures newer than since from /var/log/auth.log.
// rsyslog writes either the traditional "Dec 13 13:17:43 host sshd[123]: msg"
// (Debian, Ubuntu 22.04) or RFC 3339 "2026-12-13T13:17:43.123456+00:00 host
// sshd[123]: msg" (Ubuntu 24.04). The traditional format has no year: it is
// this year, or last year when that would put the line in the future. Lines
// without a time are skipped.
func ParseAuthLog(data string, since, now time.Time, loc *time.Location) []Failure {
	var out []Failure
	for _, line := range strings.Split(data, "\n") {
		t, rest, ok := syslogTime(line, now, loc)
		if !ok || t.Before(since) {
			continue
		}
		// rest: "host sshd[123]: message"
		_, rest, _ = strings.Cut(rest, " ")
		prog, msg, ok := strings.Cut(rest, ": ")
		if !ok {
			continue
		}
		name, pidPart, _ := strings.Cut(prog, "[")
		if name != "sshd" && name != "sshd-session" {
			continue
		}
		f, ok := ParseFailure(msg)
		if !ok {
			continue
		}
		f.PID, _ = strconv.Atoi(strings.TrimSuffix(pidPart, "]"))
		out = append(out, f)
	}
	return out
}

// syslogTime parses the time at the start of a syslog line and returns the
// rest of the line after it.
func syslogTime(line string, now time.Time, loc *time.Location) (time.Time, string, bool) {
	if len(line) >= 16 && line[3] == ' ' && line[15] == ' ' {
		// time.Stamp is "Jan _2 15:04:05": "_2" is a day padded with a space.
		if t, err := time.ParseInLocation(time.Stamp, line[:15], loc); err == nil {
			t = t.AddDate(now.Year(), 0, 0) // Stamp parses as year 0
			if t.After(now.Add(24 * time.Hour)) {
				t = t.AddDate(-1, 0, 0)
			}
			return t, line[16:], true
		}
	}
	first, rest, ok := strings.Cut(line, " ")
	if !ok {
		return time.Time{}, "", false
	}
	// RFC 3339 ("+00:00"), or journalctl's short-iso style ("+0000").
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999-0700"} {
		if t, err := time.Parse(layout, first); err == nil {
			return t, rest, true
		}
	}
	return time.Time{}, "", false
}
