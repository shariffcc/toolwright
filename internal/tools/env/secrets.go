package env

import (
	"bytes"
	"strings"

	"github.com/shariffcc/toolwright/internal/redact"
)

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
		// The patterns live in internal/redact so the audit log and the MCP
		// server hide exactly what this check blocks.
		for _, p := range redact.Secrets {
			if m := p.FindString(line); m != "" {
				hits = append(hits, secretHit{Line: i + 1, Pattern: p.Name, Preview: preview(m)})
			}
		}
	}
	return hits
}

// preview keeps only the first 4 characters: enough to find the spot, never
// enough to use the secret.
func preview(s string) string {
	if len(s) <= 4 {
		return "…"
	}
	return s[:4] + "…"
}

// isBinary uses git's own heuristic: a NUL byte in the first 8 KiB.
func isBinary(data []byte) bool {
	return bytes.IndexByte(data[:min(len(data), 8<<10)], 0) >= 0
}
