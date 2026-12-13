package env

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"
)

// Entry is one KEY=value assignment from a dotenv file.
type Entry struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	Line  int    `json:"line"` // 1-based line where the assignment starts
}

// LineError describes one malformed line.
type LineError struct {
	Line int    `json:"line"`
	Msg  string `json:"message"`
}

func (e LineError) Error() string { return fmt.Sprintf("line %d: %s", e.Line, e.Msg) }

// ParseErrors collects every malformed line of a file. Parse returns it as
// its error but still returns the entries it could read, so one typo does
// not hide the rest of the file. Unpack it with errors.As.
type ParseErrors []LineError

func (p ParseErrors) Error() string {
	if len(p) == 1 {
		return p[0].Error()
	}
	return fmt.Sprintf("%s (and %d more)", p[0].Error(), len(p)-1)
}

// keyRe is what most dotenv loaders accept as a variable name.
var keyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)

// Parse reads dotenv syntax:
//
//	KEY=value               # inline comment after whitespace
//	export KEY=value
//	KEY='literal $value'    # single quotes: no escapes
//	KEY="line1\nline2"      # double quotes: \n \r \t \" \\ escapes; may span lines
//
// Duplicate keys are returned as-is (the caller decides what to report).
// If some lines are malformed the error is a ParseErrors and the returned
// entries hold everything that did parse.
func Parse(data []byte) ([]Entry, error) {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")) // UTF-8 BOM some editors add
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	lines := strings.Split(text, "\n")

	var entries []Entry
	var errs ParseErrors
	for i := 0; i < len(lines); i++ {
		lineNo := i + 1
		line := strings.TrimSpace(lines[i])
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if rest, ok := cutExport(line); ok {
			line = rest
		}
		rawKey, rawValue, ok := strings.Cut(line, "=")
		if !ok {
			errs = append(errs, LineError{lineNo, "expected KEY=value"})
			continue
		}
		key := strings.TrimSpace(rawKey)
		if !keyRe.MatchString(key) {
			errs = append(errs, LineError{lineNo, fmt.Sprintf("invalid key %q", key)})
			continue
		}

		value, consumed, err := parseValue(rawValue, lines[i+1:])
		if err != "" {
			errs = append(errs, LineError{lineNo, err})
			continue // resume on the next line: a stray quote must not swallow the file
		}
		entries = append(entries, Entry{Key: key, Value: value, Line: lineNo})
		i += consumed // skip the extra lines a multi-line value used
	}
	if len(errs) > 0 {
		return entries, errs
	}
	return entries, nil
}

// cutExport strips a leading "export " (shell-compatible files use it).
func cutExport(line string) (string, bool) {
	rest, ok := strings.CutPrefix(line, "export")
	if !ok || rest == "" || (rest[0] != ' ' && rest[0] != '\t') {
		return line, false // e.g. a key named "exported"
	}
	return strings.TrimLeft(rest, " \t"), true
}

// parseValue parses what follows '='. next holds the following lines, used
// when a quoted value spans lines; consumed reports how many of them it used.
// A non-empty msg means the value is malformed.
func parseValue(raw string, next []string) (value string, consumed int, msg string) {
	v := strings.TrimLeft(raw, " \t")
	if v == "" {
		return "", 0, ""
	}
	quote := v[0]
	if quote != '\'' && quote != '"' {
		return unquoted(raw), 0, ""
	}

	// Collect text until the closing quote, joining lines with "\n".
	body := v[1:]
	for {
		if end := closingQuote(body, quote); end >= 0 {
			after := strings.TrimSpace(body[end+1:])
			if after != "" && !strings.HasPrefix(after, "#") {
				// The text is not echoed: it may be part of a secret.
				return "", 0, "unexpected text after closing quote"
			}
			inner := body[:end]
			if quote == '"' {
				inner = unescape(inner)
			}
			return inner, consumed, ""
		}
		if consumed >= len(next) {
			return "", 0, fmt.Sprintf("unterminated %c quote", quote)
		}
		body += "\n" + next[consumed]
		consumed++
	}
}

// unquoted returns an unquoted value without its inline comment. '#' starts
// a comment only after whitespace, so URLs like "https://x/#a" survive.
func unquoted(raw string) string {
	for i := 0; i < len(raw); i++ {
		if raw[i] == '#' && i > 0 && (raw[i-1] == ' ' || raw[i-1] == '\t') {
			raw = raw[:i]
			break
		}
	}
	return strings.TrimSpace(raw)
}

// closingQuote finds the index of the closing quote. Inside double quotes a
// backslash escapes the next character; single quotes have no escapes.
func closingQuote(s string, quote byte) int {
	for i := 0; i < len(s); i++ {
		switch {
		case quote == '"' && s[i] == '\\':
			i++ // skip the escaped character
		case s[i] == quote:
			return i
		}
	}
	return -1
}

func unescape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 == len(s) {
			b.WriteByte(s[i])
			continue
		}
		i++
		switch s[i] {
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case '"', '\\':
			b.WriteByte(s[i])
		default: // unknown escape: keep it as written
			b.WriteByte('\\')
			b.WriteByte(s[i])
		}
	}
	return b.String()
}
