package env

import (
	"bytes"
	"regexp"
	"strings"
)

// secretPattern is one kind of credential the staged-file scan looks for.
type secretPattern struct {
	name string
	re   *regexp.Regexp
}

// secretPatterns are deliberately specific (fixed prefixes, exact lengths) so
// the pre-commit hook rarely blocks a commit for nothing.
var secretPatterns = []secretPattern{
	{"AWS access key ID", regexp.MustCompile(`\b(AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{"AWS secret access key", regexp.MustCompile(`(?i:aws_secret_access_key)\s*[=:]\s*["']?[A-Za-z0-9/+=]{40}`)},
	{"private key", regexp.MustCompile(`-----BEGIN (RSA |EC |DSA |OPENSSH |PGP |ENCRYPTED )?PRIVATE KEY( BLOCK)?-----`)},
	{"GitHub token", regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{36,}\b`)},
	{"GitHub fine-grained token", regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{22,}`)},
	{"Slack token", regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}`)},
	{"Google API key", regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}`)},
	{"Stripe live key", regexp.MustCompile(`\b[sr]k_live_[0-9a-zA-Z]{24,}\b`)},
}

// secretHit is one match: the line and a preview that is safe to print.
type secretHit struct {
	Line    int
	Pattern string
	Preview string
}

// scanSecrets reports at most one hit per (line, pattern).
func scanSecrets(data []byte) []secretHit {
	var hits []secretHit
	for i, line := range strings.Split(string(data), "\n") {
		for _, p := range secretPatterns {
			if m := p.re.FindString(line); m != "" {
				hits = append(hits, secretHit{Line: i + 1, Pattern: p.name, Preview: redact(m)})
			}
		}
	}
	return hits
}

// redact keeps only the first 4 characters: enough to find the spot, never
// enough to use the secret.
func redact(s string) string {
	if len(s) <= 4 {
		return "…"
	}
	return s[:4] + "…"
}

// isBinary uses git's own heuristic: a NUL byte in the first 8 KiB.
func isBinary(data []byte) bool {
	return bytes.IndexByte(data[:min(len(data), 8<<10)], 0) >= 0
}
