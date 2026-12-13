package redact

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Built at run time so this file never contains a real-looking secret that
// scanners (including tw env itself) would flag.
var (
	awsKey      = "AKIA" + "ABCDEFGHIJKLMNOP"
	githubToken = "ghp_" + "abcdefghijklmnopqrstuvwxyz0123456789"
)

func TestString(t *testing.T) {
	cases := map[string]string{
		"key " + awsKey + " used":                              "key [redacted] used",
		"token=" + githubToken:                                 "token=[redacted]",
		"nothing secret here":                                  "nothing secret here",
		"GET https://api.example.com/v1?token=abc#frag":        "GET https://api.example.com/v1",
		"db postgres://app:hunter2@db:5432/prod ok":            "db postgres://db:5432/prod ok",
		"https://example.com/plain":                            "https://example.com/plain",
		"clone https://" + githubToken + "@github.com/x/y.git": "clone https://github.com/x/y.git",
	}
	for in, want := range cases {
		assert.Equal(t, want, String(in), in)
	}
}

// Values after a secret-looking name are masked; the name stays so the
// reader still sees what was there.
func TestStringAssignments(t *testing.T) {
	cases := map[string]string{
		"node server.js --password=hunter2 --port 80": "node server.js --password=[redacted] --port 80",
		"mysqld --password hunter2":                   "mysqld --password [redacted]",
		"PASSWORD: hunter2":                           "PASSWORD: [redacted]",
		"DB_PASSWD=x y":                               "DB_PASSWD=[redacted] y",
		"api_key=abc123 apikey: def API-KEY=ghi":      "api_key=[redacted] apikey: [redacted] API-KEY=[redacted]",
		"secret = s3cr3t":                             "secret = [redacted]",
		"Authorization: Bearer abc.def end":           "Authorization: [redacted] end",
		"curl -H 'authorization: Basic dXNlcjpw'":     "curl -H 'authorization: [redacted]",
		"sent bearer eyJhbGciOi to server":            "sent bearer [redacted] to server",
		"passwordless login enabled":                  "passwordless login enabled",
	}
	for in, want := range cases {
		assert.Equal(t, want, String(in), in)
	}
	// Running it twice changes nothing more.
	once := String("--password=hunter2 token: x")
	assert.Equal(t, once, String(once))
}

// The pre-commit hook's patterns are unchanged by the String-only list.
func TestSecretsUnchanged(t *testing.T) {
	assert.Len(t, Secrets, 8)
	for _, p := range Secrets {
		assert.Empty(t, p.FindString("password=hunter2 Authorization: Bearer x"), p.Name)
	}
}

func TestURLLeavesNonURLsAlone(t *testing.T) {
	assert.Equal(t, "not a url", URL("not a url"))
	assert.Equal(t, "file:///etc/passwd", URL("file:///etc/passwd"))
	assert.Equal(t, "https://example.com", URL("https://example.com?"))
}

func TestValue(t *testing.T) {
	in := map[string]any{
		"url":    "https://x.example/?q=1",
		"list":   []any{"a", awsKey, 3.0},
		"names":  []string{githubToken},
		"nested": map[string]any{"k": awsKey},
		"n":      42.0,
		"b":      true,
	}
	got := Value(in).(map[string]any)
	assert.Equal(t, "https://x.example/", got["url"])
	assert.Equal(t, []any{"a", Mask, 3.0}, got["list"])
	assert.Equal(t, []string{Mask}, got["names"])
	assert.Equal(t, map[string]any{"k": Mask}, got["nested"])
	assert.Equal(t, 42.0, got["n"])
	assert.Equal(t, true, got["b"])
	assert.Equal(t, awsKey, in["nested"].(map[string]any)["k"], "the input is not modified")
}
