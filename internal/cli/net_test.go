package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/platform/platformtest"
	"github.com/shariffcc/toolwright/internal/testutil"
	netinfo "github.com/shariffcc/toolwright/internal/tools/net"
)

// netJSONGolden stores v as indented JSON, for the *_json goldens of the
// net, dns, http and version --check commands.
func netJSONGolden(t *testing.T, name string, v any) {
	t.Helper()
	b, err := json.MarshalIndent(v, "", "  ")
	require.NoError(t, err)
	testutil.Golden(t, name, append(b, '\n'))
}

func netSampleReport() netinfo.Report {
	ms := 12.3
	return netinfo.Report{
		Interfaces: []netinfo.Interface{
			{Name: "eth0", State: "up", MAC: "52:54:00:12:34:56", MTU: 1500, IPv4: []string{"192.168.1.20/24"}, IPv6: []string{"fe80::5054:ff:fe12:3456/64"}},
			{Name: "wlan0", State: "down", MAC: "aa:bb:cc:dd:ee:ff", MTU: 1500, IPv4: []string{}, IPv6: []string{}},
		},
		Gateways: []netinfo.Gateway{
			{Family: "ipv4", Address: "192.168.1.1", Interface: "eth0", Metric: 100},
			{Family: "ipv6", Address: "fe80::1", Interface: "eth0", Metric: 1024},
		},
		DNS: netinfo.DNS{
			Servers: []string{"127.0.0.53"}, Search: []string{"lan"}, Stub: true,
			Upstream: []netinfo.Upstream{{Scope: "eth0", Servers: []string{"192.168.1.1"}}},
		},
		Public: []netinfo.PublicIP{
			{Family: "ipv4", Address: "203.0.113.7", Source: "https://api.ipify.org"},
			{Family: "ipv6", Source: "https://api6.ipify.org", Error: "network unreachable"},
		},
		Latency: []netinfo.Latency{
			{Target: "1.1.1.1:443", Ms: &ms},
			{Target: "8.8.8.8:443", Error: "timeout"},
		},
		RemoteOK: 2, RemoteFailed: 2,
	}
}

func TestRenderNetGolden(t *testing.T) {
	r, buf := plainRenderer()
	renderNet(r, netSampleReport())
	testutil.Golden(t, "net_plain", buf.Bytes())
	netJSONGolden(t, "net_json", netSampleReport())
}

// netFakeRoot is a filesystem root with routes and resolv.conf, and a
// config file (for the user isolate() set up) holding the given [net].
func netFakeRoot(t *testing.T, configPath, netSection string) platform.FS {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"/proc/net/route":  "Iface\tDestination\tGateway\tFlags\tRefCnt\tUse\tMetric\tMask\tMTU\tWindow\tIRTT\neth0\t00000000\t0101A8C0\t0003\t0\t0\t100\t00000000\t0\t0\t0\n",
		"/etc/resolv.conf": "nameserver 192.168.1.1\n",
		configPath:         netSection,
	}
	for name, body := range files {
		p := filepath.Join(root, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
	}
	return platform.OSFS{Root: root}
}

func TestNetJSONWithLocalServers(t *testing.T) {
	cfgPath := isolate(t)
	ipSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "203.0.113.7\n") }))
	defer ipSrv.Close()
	port := listen(t)
	section := fmt.Sprintf("[net]\npublic_ip_url = %q\npublic_ip6_url = \"\"\nlatency_targets = [\"127.0.0.1:%d\"]\n", ipSrv.URL, port)

	code, out, _ := runFake(t, netFakeRoot(t, cfgPath, section), &platformtest.FakeRunner{}, "net", "--json")
	require.Equal(t, apperr.ExitOK, code, out)
	var env struct {
		OK   bool           `json:"ok"`
		Data netinfo.Report `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	assert.True(t, env.OK)
	require.Len(t, env.Data.Public, 1)
	assert.Equal(t, "203.0.113.7", env.Data.Public[0].Address)
	require.Len(t, env.Data.Latency, 1)
	assert.NotNil(t, env.Data.Latency[0].Ms)
	assert.Equal(t, "192.168.1.1", env.Data.Gateways[0].Address)
	assert.Equal(t, []string{"192.168.1.1"}, env.Data.DNS.Servers)
}

func TestNetEveryRemoteCheckFailingIsNetworkUnavailable(t *testing.T) {
	cfgPath := isolate(t)
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL
	closed.Close()
	section := fmt.Sprintf("[net]\npublic_ip_url = %q\npublic_ip6_url = \"\"\nlatency_targets = [%q]\n",
		closedURL, closedURL[len("http://"):]) // refused, quickly

	code, out, _ := runFake(t, netFakeRoot(t, cfgPath, section), &platformtest.FakeRunner{}, "net", "--json")
	assert.Equal(t, apperr.ExitError, code)
	var env struct {
		OK    bool           `json:"ok"`
		Data  netinfo.Report `json:"data"`
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
		Warnings []string `json:"warnings"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	assert.Equal(t, string(apperr.CodeNetworkUnavailable), env.Error.Code)
	assert.NotEmpty(t, env.Data.Gateways, "the local parts are still reported")
	assert.Len(t, env.Warnings, 2)
}

func TestNetLocalNeverLeavesTheMachine(t *testing.T) {
	cfgPath := isolate(t)
	// Remote targets that would fail the test if they were contacted.
	hit := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit = true }))
	defer srv.Close()
	section := fmt.Sprintf("[net]\npublic_ip_url = %q\nlatency_targets = []\n", srv.URL)

	code, out, stderr := runFake(t, netFakeRoot(t, cfgPath, section), &platformtest.FakeRunner{}, "net", "--local", "--plain")
	assert.Equal(t, apperr.ExitOK, code, stderr)
	assert.Contains(t, out, "skipped (local only)")
	assert.Contains(t, out, "192.168.1.1 (eth0)")
	assert.False(t, hit)
}
