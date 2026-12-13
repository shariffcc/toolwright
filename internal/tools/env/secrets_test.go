package env

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestScanSecrets(t *testing.T) {
	// Fake credentials built from pieces so this file itself does not trip
	// secret scanners (including ours, via the pre-commit hook).
	tests := []struct {
		line    string
		pattern string // "" = no hit expected
	}{
		{"key = " + fakeAWSKey, "AWS access key ID"},
		{"ASIA" + strings.Repeat("Z", 16), "AWS access key ID"},
		{"AKIA" + strings.Repeat("Z", 15), ""}, // too short
		{"AWS_SECRET_ACCESS_KEY=\"" + strings.Repeat("a/B+", 10) + "\"", "AWS secret access key"},
		{"-----BEGIN RSA " + "PRIVATE KEY-----", "private key"},
		{"-----BEGIN " + "PRIVATE KEY-----", "private key"},
		{"-----BEGIN PGP PRIVATE " + "KEY BLOCK-----", "private key"},
		{"-----BEGIN PUBLIC KEY-----", ""},
		{"token: ghp_" + strings.Repeat("a1", 18), "GitHub token"},
		{"github_pat_" + strings.Repeat("A_1", 8), "GitHub fine-grained token"},
		{"xoxb-" + strings.Repeat("1", 12), "Slack token"},
		{"AIza" + strings.Repeat("x", 35), "Google API key"},
		{"sk_live_" + strings.Repeat("a", 24), "Stripe live key"},
		{"sk_test_" + strings.Repeat("a", 24), ""},
		{"nothing to see here", ""},
	}
	for _, tt := range tests {
		t.Run(tt.line, func(t *testing.T) {
			hits := scanSecrets([]byte("first line\n" + tt.line))
			if tt.pattern == "" {
				assert.Empty(t, hits)
				return
			}
			if assert.Len(t, hits, 1) {
				assert.Equal(t, tt.pattern, hits[0].Pattern)
				assert.Equal(t, 2, hits[0].Line)
				assert.LessOrEqual(t, len([]rune(hits[0].Preview)), 5, "preview must be redacted")
			}
		})
	}
}

func TestPreview(t *testing.T) {
	assert.Equal(t, "AKIA…", preview(fakeAWSKey))
	assert.Equal(t, "…", preview("abc"))
}

func TestIsBinary(t *testing.T) {
	assert.False(t, isBinary([]byte("plain text")))
	assert.True(t, isBinary([]byte("a\x00b")))
	assert.False(t, isBinary(nil))
}
