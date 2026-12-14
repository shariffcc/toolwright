package history

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

// bashTimestamp is a bash history timestamp line, written when
// HISTTIMEFORMAT is set: '#' followed by Unix seconds, alone on its line.
var bashTimestamp = regexp.MustCompile(`^#(\d+)$`)

// parseBash reads ~/.bash_history. Without timestamps, each line is one
// command. With timestamps, bash (5.0+) treats every line up to the next
// timestamp as the same command, so multi-line commands stay whole; lines
// before the first timestamp are still one command each.
func parseBash(data []byte) []Entry {
	var out []Entry
	var cur *Entry
	flush := func() {
		if cur != nil && strings.TrimSpace(cur.Command) != "" {
			out = append(out, *cur)
		}
		cur = nil
	}
	for _, line := range splitLines(string(data)) {
		if m := bashTimestamp.FindStringSubmatch(line); m != nil {
			flush()
			cur = &Entry{Shell: Bash, Time: unix(m[1])}
			continue
		}
		if cur == nil {
			if strings.TrimSpace(line) != "" {
				out = append(out, Entry{Shell: Bash, Command: line})
			}
			continue
		}
		if cur.Command == "" {
			cur.Command = line
		} else {
			cur.Command += "\n" + line
		}
	}
	flush()
	return out
}

// zshExtended is zsh's EXTENDED_HISTORY line: ": <start>:<duration>;cmd".
// (?s) lets . match the newlines of a multi-line command.
var zshExtended = regexp.MustCompile(`(?s)^: *(\d+):(\d+);(.*)$`)

// parseZsh reads ~/.zsh_history in either format: extended (with times) or
// plain (one command per line). A line ending in a backslash continues on
// the next line: zsh writes each newline inside a command as "\" + newline.
func parseZsh(data []byte) []Entry {
	lines := splitLines(unmetafy(data))
	var out []Entry
	for i := 0; i < len(lines); i++ {
		cmd := lines[i]
		for strings.HasSuffix(cmd, `\`) && i+1 < len(lines) {
			i++
			cmd = cmd[:len(cmd)-1] + "\n" + lines[i]
		}
		e := Entry{Shell: Zsh, Command: cmd}
		if m := zshExtended.FindStringSubmatch(cmd); m != nil {
			e.Time, e.Command = unix(m[1]), m[3]
		}
		if strings.TrimSpace(e.Command) != "" {
			out = append(out, e)
		}
	}
	return out
}

// zshMeta is the byte zsh writes before a "metafied" byte. zsh stores some
// bytes (0x83-0xa2 and a few others, which includes most UTF-8 bytes) as
// Meta followed by the byte XOR 0x20. Without undoing this, non-ASCII
// commands come out garbled.
const zshMeta = 0x83

func unmetafy(data []byte) string {
	out := make([]byte, 0, len(data))
	for i := 0; i < len(data); i++ {
		if data[i] == zshMeta && i+1 < len(data) {
			i++
			out = append(out, data[i]^0x20)
			continue
		}
		out = append(out, data[i])
	}
	return string(out)
}

// parseFish reads fish_history, a YAML-like format: each command starts
// with a line "- cmd: <command>", followed by indented "when: <unix time>"
// and "paths:" lines. fish escapes the command: "\\" is a backslash and
// "\n" a newline.
func parseFish(data []byte) []Entry {
	var out []Entry
	for _, line := range splitLines(string(data)) {
		switch {
		case strings.HasPrefix(line, "- cmd: "):
			out = append(out, Entry{Shell: Fish, Command: fishUnescape(strings.TrimPrefix(line, "- cmd: "))})
		case strings.HasPrefix(line, "  when: ") && len(out) > 0:
			out[len(out)-1].Time = unix(strings.TrimSpace(strings.TrimPrefix(line, "  when: ")))
		}
	}
	kept := out[:0]
	for _, e := range out {
		if strings.TrimSpace(e.Command) != "" {
			kept = append(kept, e)
		}
	}
	return kept
}

func fishUnescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			switch s[i+1] {
			case '\\':
				b.WriteByte('\\')
				i++
				continue
			case 'n':
				b.WriteByte('\n')
				i++
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// splitLines splits on newlines, dropping a final empty line and any
// carriage return before a newline.
func splitLines(s string) []string {
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil
	}
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSuffix(l, "\r")
	}
	return lines
}

// unix turns Unix seconds into a UTC time; zero when it does not parse.
func unix(s string) time.Time {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 {
		return time.Time{}
	}
	return time.Unix(n, 0).UTC()
}
