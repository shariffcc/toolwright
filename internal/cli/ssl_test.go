package cli

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/testutil"
	"github.com/shariffcc/toolwright/internal/tools/ssl"
)

func TestRenderSSLGolden(t *testing.T) {
	r, buf := plainRenderer()
	exp := time.Date(2027, 2, 22, 12, 0, 0, 0, time.UTC)
	renderSSL(r, ssl.Report{WarnDays: 14, Certificates: []ssl.Cert{
		{Domain: "example.com", Status: ssl.StatusOK, DaysLeft: 73, NotAfter: exp, Issuer: "Example CA", TLSVersion: "TLS 1.3", ChainValid: true},
		{Domain: "old.example.com", Status: ssl.StatusExpiring, DaysLeft: 5, NotAfter: exp, Issuer: "Example CA", TLSVersion: "TLS 1.2", ChainValid: true},
		{Domain: "self.example.com", Status: ssl.StatusInvalid, DaysLeft: 300, NotAfter: exp, Issuer: "self.example.com", TLSVersion: "TLS 1.3", ChainError: "x509: certificate signed by unknown authority"},
		{Domain: "down.example.com", Status: ssl.StatusError, Error: "dial tcp: connection refused"},
	}})
	testutil.Golden(t, "ssl_plain", buf.Bytes())
}

func TestSSLUsageErrors(t *testing.T) {
	isolate(t)
	cases := [][]string{
		{"ssl"},                                  // no domains anywhere
		{"ssl", "ftp://example.com"},             // bad target
		{"ssl", "example.com", "--warn-days=-1"}, // negative
	}
	for _, args := range cases {
		code, _, _ := run(t, args...)
		assert.Equal(t, apperr.ExitUsage, code, "%v", args)
	}
}

// Connection failures are a failed check (exit 3), not a crash. Port 1 on
// localhost is closed, so no network is needed.
func TestSSLUnreachableIsCheckFailure(t *testing.T) {
	isolate(t)
	file := filepath.Join(t.TempDir(), "domains.txt")
	assert.NoError(t, os.WriteFile(file, []byte("# comment\n127.0.0.1:1\n"), 0o600))

	code, out, _ := run(t, "ssl", "--file", file, "--timeout", "2s", "--json")
	assert.Equal(t, apperr.ExitCheckFailed, code)
	assert.Contains(t, out, `"status": "error"`)
	assert.Contains(t, out, `"code": "check_failed"`)
}
