package systemd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/user"
	"slices"
	"strconv"
	"time"
)

// Entry is one journal record.
type Entry struct {
	Time       time.Time `json:"time"`
	Unit       string    `json:"unit,omitempty"`
	Identifier string    `json:"identifier,omitempty"` // SYSLOG_IDENTIFIER, e.g. "sshd"
	PID        int       `json:"pid,omitempty"`
	Priority   int       `json:"priority"` // 0 emerg … 7 debug; -1 when missing
	Message    string    `json:"message"`
}

// JournalQuery selects journal entries. Fields of different kinds are ANDed
// by journalctl; several values of one kind are ORed.
type JournalQuery struct {
	Units       []string // system units (-u)
	UserUnits   []string // units of the user manager (--user-unit)
	Identifiers []string // syslog identifiers (-t), e.g. "sshd", "sshd-session"
	Lines       int      // last N entries (-n); 0 = no limit
	Since       string   // journalctl --since syntax, e.g. "-24h" or "2026-12-13 08:00"
	Priority    string   // e.g. "err" or "0..3"
	// Matches are raw journal field matches, "FIELD=value", e.g.
	// "_UID=1000". Different fields are ANDed, like the options above; a
	// "+" between terms is OR (journalctl(1)).
	Matches []string
}

// Journal runs `journalctl -o json` with the query and returns the entries,
// oldest first. Without access to the system journal journalctl still exits
// 0 and only prints a hint, so callers check SystemJournalReadable first.
func (c Client) Journal(ctx context.Context, q JournalQuery) ([]Entry, error) {
	// "--opt=value" keeps each value in the same argument as its option,
	// so a value that starts with "-" can never be read as another option.
	args := []string{"--no-pager", "--quiet", "--output=json"}
	for _, u := range q.Units {
		args = append(args, "--unit="+u)
	}
	for _, u := range q.UserUnits {
		args = append(args, "--user-unit="+u)
	}
	for _, id := range q.Identifiers {
		args = append(args, "--identifier="+id)
	}
	if q.Lines > 0 {
		args = append(args, "--lines="+strconv.Itoa(q.Lines))
	}
	if q.Since != "" {
		args = append(args, "--since="+q.Since)
	}
	if q.Priority != "" {
		args = append(args, "--priority="+q.Priority)
	}
	if len(q.Matches) > 0 {
		// Matches are positional; "--" keeps them from being read as options.
		args = append(append(args, "--"), q.Matches...)
	}
	out, err := c.run(ctx, "journalctl", args...)
	if err != nil {
		return nil, err
	}
	return ParseJournalJSON(out), nil
}

// ParseJournalJSON decodes `journalctl -o json` output: one JSON object per
// line (NDJSON). Lines that do not decode are skipped.
func ParseJournalJSON(data []byte) []Entry {
	var entries []Entry
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64<<10), 16<<20) // journal lines can be long
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		// Every journal field is a string, except MESSAGE and friends,
		// which become an array of byte values when they are not valid
		// UTF-8. json.RawMessage keeps them undecoded until we know which.
		var raw map[string]json.RawMessage
		if json.Unmarshal(line, &raw) != nil {
			continue
		}
		e := Entry{Priority: -1}
		if us, err := strconv.ParseInt(field(raw, "__REALTIME_TIMESTAMP"), 10, 64); err == nil {
			e.Time = time.UnixMicro(us).UTC()
		}
		e.Unit = entryUnit(raw)
		e.Identifier = field(raw, "SYSLOG_IDENTIFIER")
		if p, err := strconv.Atoi(field(raw, "_PID")); err == nil {
			e.PID = p
		}
		if p, err := strconv.Atoi(field(raw, "PRIORITY")); err == nil {
			e.Priority = p
		}
		e.Message = field(raw, "MESSAGE")
		entries = append(entries, e)
	}
	return entries
}

// unitFields name the unit an entry is about, most specific first. When
// systemd itself logs about a unit ("twfail.service: Failed with result
// 'exit-code'"), the sender is PID 1, so _SYSTEMD_UNIT is "init.scope" and
// the unit in question is in UNIT (USER_UNIT for the user manager).
var unitFields = []string{"USER_UNIT", "UNIT", "_SYSTEMD_USER_UNIT", "_SYSTEMD_UNIT"}

func entryUnit(raw map[string]json.RawMessage) string {
	for _, name := range unitFields {
		if u := field(raw, name); u != "" {
			return u
		}
	}
	return ""
}

// field returns a journal field as text. journalctl -o json writes a value
// as a JSON string, as an array of byte values when it is not valid UTF-8,
// and as an array of those when the entry has the field more than once;
// then the first value is used. Anything else is empty.
func field(raw map[string]json.RawMessage, name string) string {
	v, ok := raw[name]
	if !ok {
		return ""
	}
	if s, ok := fieldValue(v); ok {
		return s
	}
	var multi []json.RawMessage
	if json.Unmarshal(v, &multi) == nil && len(multi) > 0 {
		s, _ := fieldValue(multi[0])
		return s
	}
	return ""
}

// fieldValue decodes one value: a string, or an array of byte values.
func fieldValue(v json.RawMessage) (string, bool) {
	var s string
	if json.Unmarshal(v, &s) == nil {
		return s, true
	}
	var nums []int
	if json.Unmarshal(v, &nums) == nil {
		b := make([]byte, 0, len(nums))
		for _, n := range nums {
			b = append(b, byte(n)) //nolint:gosec // journal byte values are 0-255
		}
		return string(b), true
	}
	return "", false
}

// journalGroups can read the whole system journal on Debian and Ubuntu:
// systemd-journal always, and adm through the ACL journald sets up there
// (systemd-journald(8)). wheel is a Fedora/Arch group, not used here.
var journalGroups = []string{"adm", "systemd-journal"}

// CanReadSystemJournal reports whether this process can read other users'
// and system journal entries: it runs as root, or one of its groups (the
// real supplementary groups of the process, not the user's groups in
// /etc/group, which change only at the next login) is a journal group.
func CanReadSystemJournal() bool {
	if os.Geteuid() == 0 {
		return true
	}
	gids, err := os.Getgroups()
	if err != nil {
		return false
	}
	gids = append(gids, os.Getegid())
	names := make([]string, 0, len(gids))
	for _, gid := range gids {
		if g, err := user.LookupGroupId(strconv.Itoa(gid)); err == nil {
			names = append(names, g.Name)
		}
	}
	return SystemJournalReadable(os.Geteuid(), names)
}

// SystemJournalReadable reports whether a process with this effective uid
// and these group names can read other users' and system journal entries.
// Without it, journalctl silently shows only the user's own entries.
func SystemJournalReadable(euid int, groups []string) bool {
	if euid == 0 {
		return true
	}
	for _, g := range groups {
		if slices.Contains(journalGroups, g) {
			return true
		}
	}
	return false
}
