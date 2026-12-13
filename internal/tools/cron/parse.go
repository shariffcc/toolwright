package cron

import (
	"bufio"
	"bytes"
	"strings"
	"unicode"
)

// entry is one job line of a crontab.
type entry struct {
	line    int // 1-based, for file:line
	sched   Schedule
	user    string // only in /etc/crontab and /etc/cron.d
	command string // up to the first unescaped %, as cron runs it
}

// parse reads a crontab. withUser is true for /etc/crontab and /etc/cron.d,
// whose lines have a user field after the schedule. Bad lines and CRON_TZ
// become warnings; the good lines are still returned.
func (c *collector) parse(name string, data []byte, withUser bool) []entry {
	var out []entry
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		// A job starts with a minute (digit or "*") or an @-macro; anything
		// else with "=" sets a variable, like cron's load_env.
		if line[0] != '@' && line[0] != '*' && !isDigit(line[0]) {
			if key, _, ok := strings.Cut(line, "="); ok {
				if strings.TrimSpace(key) == "CRON_TZ" {
					c.warn("%s:%d: CRON_TZ is not supported by Debian's cron: times are in the system time zone", name, n)
				}
				continue
			}
			c.warn("%s:%d: not a job or a variable, skipped", name, n)
			continue
		}

		nSched := 5
		if line[0] == '@' {
			nSched = 1
		}
		nFields := nSched
		if withUser {
			nFields++
		}
		fields, rest := splitFields(line, nFields)
		if len(fields) < nFields || rest == "" {
			c.warn("%s:%d: too few fields, skipped", name, n)
			continue
		}
		sched, err := Parse(strings.Join(fields[:nSched], " "))
		if err != nil {
			c.warn("%s:%d: %v, skipped", name, n, err)
			continue
		}
		e := entry{line: n, sched: sched, command: cronCommand(rest)}
		if withUser {
			e.user = fields[nSched]
		}
		out = append(out, e)
	}
	if err := sc.Err(); err != nil {
		// A line over 1 MiB, or a read error: the rest is not read.
		c.warn("%s: reading stopped: %v", name, err)
	}
	return out
}

// splitFields takes the first n whitespace-separated fields of line and
// returns them with the rest of the line, whose own spacing is kept.
func splitFields(line string, n int) (fields []string, rest string) {
	rest = line
	for range n {
		rest = strings.TrimLeftFunc(rest, unicode.IsSpace)
		if rest == "" {
			break
		}
		end := strings.IndexFunc(rest, unicode.IsSpace)
		if end < 0 {
			end = len(rest)
		}
		fields = append(fields, rest[:end])
		rest = rest[end:]
	}
	return fields, strings.TrimSpace(rest)
}

// cronCommand returns what cron runs, following do_command.c: the first
// unescaped "%" ends the command (what follows is its stdin). A backslash
// escapes the next character: "\\%" becomes "%", and before anything else
// the backslash stays, so in "\\\\%" the second backslash is the escaped
// one and the "%" still ends the command.
func cronCommand(s string) string {
	var b strings.Builder
	escaped := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case escaped:
			if ch != '%' {
				b.WriteByte('\\') // keep the backslash: it escaped nothing cron knows
			}
			b.WriteByte(ch)
			escaped = false
		case ch == '\\':
			escaped = true
		case ch == '%':
			return strings.TrimSpace(b.String())
		default:
			b.WriteByte(ch)
		}
	}
	if escaped {
		b.WriteByte('\\')
	}
	return b.String()
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }
