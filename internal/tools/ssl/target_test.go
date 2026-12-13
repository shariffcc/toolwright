package ssl_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/tools/ssl"
)

func TestParseTarget(t *testing.T) {
	tests := []struct {
		in      string
		host    string
		port    int
		addr    string
		wantErr bool
	}{
		{in: "example.com", host: "example.com", port: 443, addr: "example.com:443"},
		{in: "  Example.COM  ", host: "example.com", port: 443, addr: "example.com:443"},
		{in: "example.com:8443", host: "example.com", port: 8443, addr: "example.com:8443"},
		{in: "https://example.com", host: "example.com", port: 443, addr: "example.com:443"},
		{in: "https://example.com:8443/some/path?q=1", host: "example.com", port: 8443, addr: "example.com:8443"},
		{in: "HTTPS://Example.com/", host: "example.com", port: 443, addr: "example.com:443"},
		{in: "example.com/path", host: "example.com", port: 443, addr: "example.com:443"},
		{in: "192.0.2.1", host: "192.0.2.1", port: 443, addr: "192.0.2.1:443"},
		{in: "[::1]:8443", host: "::1", port: 8443, addr: "[::1]:8443"},
		{in: "[::1]", host: "::1", port: 443, addr: "[::1]:443"},
		{in: "::1", host: "::1", port: 443, addr: "[::1]:443"},
		{in: "https://[2001:db8::1]:9443/", host: "2001:db8::1", port: 9443, addr: "[2001:db8::1]:9443"},
		{in: "", wantErr: true},
		{in: "   ", wantErr: true},
		{in: "http://example.com", wantErr: true},
		{in: "example.com:0", wantErr: true},
		{in: "example.com:70000", wantErr: true},
		{in: "example.com:https", wantErr: true},
		{in: ":443", wantErr: true},
		{in: "https://", wantErr: true},
		{in: "a:b:c", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := ssl.ParseTarget(tt.in)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.host, got.Host)
			assert.Equal(t, tt.port, got.Port)
			assert.Equal(t, tt.addr, got.Address)
			assert.NotEmpty(t, got.Input)
		})
	}
}

func TestParseTargets(t *testing.T) {
	got, err := ssl.ParseTargets([]string{"a.test", "b.test:8443"})
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, "b.test:8443", got[1].Address)

	_, err = ssl.ParseTargets([]string{"a.test", "http://b.test"})
	assert.Error(t, err)
}

func TestReadDomainsFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "domains.txt")
	content := "# my domains\n" +
		"example.com\n" +
		"\n" +
		"   api.example.com:8443   # staging API\r\n" +
		"https://shop.example.com/\n" +
		"    # indented comment\n"
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	got, err := ssl.ReadDomainsFile(platform.OSFS{}, path)
	require.NoError(t, err)
	assert.Equal(t, []string{"example.com", "api.example.com:8443", "https://shop.example.com/"}, got)

	_, err = ssl.ReadDomainsFile(platform.OSFS{}, filepath.Join(dir, "missing.txt"))
	assert.Error(t, err)
}
