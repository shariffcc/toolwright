// Package redact finds and hides secrets in text: the credential patterns
// that `tw env` blocks commits on, plus URL credentials and query strings.
//
// Redaction is best-effort. It catches well-known token formats, not every
// secret a program might print, and the docs say so.
package redact

import (
	"net/url"
	"regexp"
)

// Pattern is one kind of credential.
type Pattern struct {
	Name string
	re   *regexp.Regexp
}

// FindString returns the first match in s, or "".
func (p Pattern) FindString(s string) string { return p.re.FindString(s) }

// Secrets are the credential patterns the `tw env` pre-commit check scans
// staged files for. They are deliberately specific (fixed prefixes, exact
// lengths) so the hook rarely blocks a commit for nothing; changing them
// changes what v1.0's hook blocks.
var Secrets = []Pattern{
	{"AWS access key ID", regexp.MustCompile(`\b(AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{"AWS secret access key", regexp.MustCompile(`(?i:aws_secret_access_key)\s*[=:]\s*["']?[A-Za-z0-9/+=]{40}`)},
	{"private key", regexp.MustCompile(`-----BEGIN (RSA |EC |DSA |OPENSSH |PGP |ENCRYPTED )?PRIVATE KEY( BLOCK)?-----`)},
	{"GitHub token", regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{36,}\b`)},
	{"GitHub fine-grained token", regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{22,}`)},
	{"Slack token", regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}`)},
	{"Google API key", regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}`)},
	{"Stripe live key", regexp.MustCompile(`\b[sr]k_live_[0-9a-zA-Z]{24,}\b`)},
}

// Mask replaces a hidden value.
const Mask = "[redacted]"

// assignments find a secret by the name in front of it ("password=…",
// "--password …", "Authorization: Bearer …"). Group 1 is the name and
// separator, which are kept; only the value is masked. They are too loose
// for the pre-commit hook (a commit message saying "token: see docs" would
// be blocked), so only String uses them, never Secrets' users.
var assignments = []*regexp.Regexp{
	regexp.MustCompile(`(?i)((?:password|passwd|pwd|secret|token|api[_-]?key)\s*[=:]\s*)\S+`),
	regexp.MustCompile(`(--password[= ])\S+`),
	regexp.MustCompile(`(?i)(authorization:\s*)\S+(?:\s+\S+)?`),
	regexp.MustCompile(`(?i)(bearer\s+)\S+`),
}

// urlPattern finds URLs with a scheme, e.g. https://… or postgres://….
var urlPattern = regexp.MustCompile(`\b[a-zA-Z][a-zA-Z0-9+.-]*://[^\s"'<>]+`)

// String hides every secret in s: matches of Secrets, values assigned to a
// secret-looking name (password=…, --password …, Authorization: …,
// Bearer …), and in URLs the user:password part, the query string and the
// fragment.
func String(s string) string {
	// URLs first: a token used as a URL user name is removed with the user
	// info, and the URL still parses.
	s = urlPattern.ReplaceAllStringFunc(s, URL)
	for _, p := range Secrets {
		s = p.re.ReplaceAllString(s, Mask)
	}
	for _, re := range assignments {
		s = re.ReplaceAllString(s, "${1}"+Mask)
	}
	return s
}

// URL removes credentials, query string and fragment from one URL. Text
// that does not parse as a URL is returned unchanged.
func URL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	changed := false
	if u.User != nil {
		u.User = nil
		changed = true
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = "", false, "", ""
		changed = true
	}
	if !changed {
		return raw
	}
	return u.String()
}

// Value redacts every string inside a decoded JSON value (maps, slices and
// strings, as produced by encoding/json), returning a new value.
func Value(v any) any {
	switch x := v.(type) {
	case string:
		return String(x)
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = Value(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = Value(val)
		}
		return out
	case []string:
		out := make([]string, len(x))
		for i, val := range x {
			out[i] = String(val)
		}
		return out
	default:
		return v
	}
}
