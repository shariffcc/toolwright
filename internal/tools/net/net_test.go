package netinfo

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/platform/platformtest"
)

const routeFixture = `Iface	Destination	Gateway 	Flags	RefCnt	Use	Metric	Mask		MTU	Window	IRTT
eth0	00000000	0101A8C0	0003	0	0	100	00000000	0	0	0
eth0	0001A8C0	00000000	0001	0	0	100	00FFFFFF	0	0	0
docker0	000011AC	00000000	0001	0	0	0	0000FFFF	0	0	0
`

const ipv6RouteFixture = `00000000000000000000000000000000 00 00000000000000000000000000000000 00 fe800000000000000000000000000001 00000400 00000001 00000000 00000003 eth0
fe800000000000000000000000000000 40 00000000000000000000000000000000 00 00000000000000000000000000000000 00000100 00000001 00000000 00000001 eth0
00000000000000000000000000000000 00 00000000000000000000000000000000 00 00000000000000000000000000000000 ffffffff 00000001 00000000 00200200 lo
`

func TestParseRoute(t *testing.T) {
	gws := parseRoute([]byte(routeFixture))
	require.Len(t, gws, 1)
	// 0101A8C0 is little-endian: 192.168.1.1, not 1.1.168.192.
	assert.Equal(t, Gateway{Family: "ipv4", Address: "192.168.1.1", Interface: "eth0", Metric: 100}, gws[0])
}

func TestParseIPv6Route(t *testing.T) {
	gws := parseIPv6Route([]byte(ipv6RouteFixture))
	require.Len(t, gws, 1, "the lo unreachable default is not a gateway")
	assert.Equal(t, Gateway{Family: "ipv6", Address: "fe80::1", Interface: "eth0", Metric: 1024}, gws[0])
}

func TestParseResolvConf(t *testing.T) {
	conf := ParseResolvConf([]byte("# generated\n; comment\nnameserver 127.0.0.53\nnameserver fe80::1%eth0\nnameserver bogus\noptions edns0\nsearch lan example.com\n"))
	assert.Equal(t, []string{"127.0.0.53", "fe80::1%eth0"}, conf.Nameservers)
	assert.Equal(t, []string{"lan", "example.com"}, conf.Search)
}

func TestParseResolvectlDNS(t *testing.T) {
	out := "Global: 1.1.1.1#cloudflare-dns.com 9.9.9.9\nLink 2 (enp3s0): 192.168.1.1 fe80::1%enp3s0\nLink 3 (wlan0):\n"
	assert.Equal(t, []Upstream{
		{Scope: "global", Servers: []string{"1.1.1.1", "9.9.9.9"}},
		{Scope: "enp3s0", Servers: []string{"192.168.1.1", "fe80::1%enp3s0"}},
	}, parseResolvectlDNS([]byte(out)))
	assert.Empty(t, parseResolvectlDNS([]byte("Global:\n")))
}

// fakeRoot writes the files Collect reads under a temp dir.
func fakeRoot(t *testing.T, resolv string) platform.FS {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"/proc/net/route":                routeFixture,
		"/proc/net/ipv6_route":           ipv6RouteFixture,
		"/sys/class/net/eth0/operstate":  "up\n",
		"/sys/class/net/wlan0/operstate": "down\n",
	}
	if resolv != "" {
		files["/etc/resolv.conf"] = resolv
	}
	for name, body := range files {
		p := filepath.Join(root, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
	}
	return platform.OSFS{Root: root}
}

func fakeInterfaces() ([]RawInterface, error) {
	return []RawInterface{
		{Name: "lo", MTU: 65536, Up: true, Loopback: true, Addrs: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/8")}},
		{Name: "eth0", MTU: 1500, MAC: "52:54:00:12:34:56", Up: true, Addrs: []netip.Prefix{
			netip.MustParsePrefix("192.168.1.20/24"), netip.MustParsePrefix("fe80::5054:ff:fe12:3456/64"),
		}},
		{Name: "wlan0", MTU: 1500, MAC: "aa:bb:cc:dd:ee:ff"},
		{Name: "veth1234", MTU: 1500, Up: true},
	}, nil
}

func TestCollectLocal(t *testing.T) {
	runner := &platformtest.FakeRunner{
		Installed: map[string]bool{"resolvectl": true},
		Responses: map[string]platformtest.Response{
			"resolvectl dns": {Stdout: "Global:\nLink 2 (eth0): 192.168.1.1\n"},
		},
	}
	d := Deps{FS: fakeRoot(t, "nameserver 127.0.0.53\nsearch lan\n"), Runner: runner, Interfaces: fakeInterfaces}
	rep, warnings, err := Collect(context.Background(), d, Options{Local: true, PublicIPURL: "http://203.0.113.1/"})
	require.NoError(t, err)
	assert.Empty(t, warnings)
	assert.True(t, rep.Local)
	assert.False(t, rep.Offline())

	require.Len(t, rep.Interfaces, 2, "lo and veth* are hidden without All")
	assert.Equal(t, "eth0", rep.Interfaces[0].Name)
	assert.Equal(t, "up", rep.Interfaces[0].State)
	assert.Equal(t, []string{"192.168.1.20/24"}, rep.Interfaces[0].IPv4)
	assert.Equal(t, []string{"fe80::5054:ff:fe12:3456/64"}, rep.Interfaces[0].IPv6)
	assert.Equal(t, "down", rep.Interfaces[1].State)
	assert.Len(t, rep.Gateways, 2)

	assert.True(t, rep.DNS.Stub)
	assert.Equal(t, []Upstream{{Scope: "eth0", Servers: []string{"192.168.1.1"}}}, rep.DNS.Upstream)
	assert.Empty(t, rep.Public, "--local never leaves the machine")
	assert.Empty(t, rep.Latency)

	cmds := runner.Cmds()
	require.Len(t, cmds, 1)
	assert.True(t, cmds[0].Detach)
	assert.Contains(t, cmds[0].Env, "LC_ALL=C")

	rep, _, err = Collect(context.Background(), d, Options{Local: true, All: true})
	require.NoError(t, err)
	assert.Len(t, rep.Interfaces, 4)
}

func TestCollectWithoutResolvConfOrResolvectl(t *testing.T) {
	d := Deps{FS: fakeRoot(t, ""), Runner: &platformtest.FakeRunner{}, Interfaces: fakeInterfaces}
	rep, warnings, err := Collect(context.Background(), d, Options{Local: true})
	require.NoError(t, err)
	assert.Equal(t, []string{"dns: /etc/resolv.conf does not exist"}, warnings)
	assert.Empty(t, rep.DNS.Servers)

	d.FS = fakeRoot(t, "nameserver 127.0.0.53\n")
	_, warnings, err = Collect(context.Background(), d, Options{Local: true})
	require.NoError(t, err)
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "resolvectl is not installed")
}

func TestCollectRemote(t *testing.T) {
	ipSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "toolwright/test", r.Header.Get("User-Agent"))
		fmt.Fprintln(w, "203.0.113.7")
	}))
	defer ipSrv.Close()
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()

	d := Deps{FS: fakeRoot(t, "nameserver 192.168.1.1\n"), Interfaces: fakeInterfaces}
	rep, warnings, err := Collect(context.Background(), d, Options{
		PublicIPURL:    ipSrv.URL,
		PublicIP6URL:   ipSrv.URL, // the server listens on 127.0.0.1 only: tcp6 cannot reach it
		LatencyTargets: []string{ln.Addr().String()},
		UserAgent:      "toolwright/test",
		Timeout:        time.Second,
	})
	require.NoError(t, err)
	require.Len(t, rep.Public, 2)
	assert.Equal(t, "203.0.113.7", rep.Public[0].Address)
	assert.Empty(t, rep.Public[0].Error)
	assert.NotEmpty(t, rep.Public[1].Error, "IPv6 lookup of an IPv4-only server fails")
	require.Len(t, rep.Latency, 1)
	require.NotNil(t, rep.Latency[0].Ms)
	assert.Equal(t, 2, rep.RemoteOK)
	assert.Equal(t, 1, rep.RemoteFailed)
	assert.False(t, rep.Offline(), "a partial failure is a warning, not offline")
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "public ipv6")
}

func TestCollectRemoteAllFailIsOffline(t *testing.T) {
	unreachable := func(context.Context, string, string) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ENETUNREACH)}
	}
	d := Deps{FS: fakeRoot(t, "nameserver 192.168.1.1\n"), Interfaces: fakeInterfaces, Dial: unreachable}
	rep, warnings, err := Collect(context.Background(), d, Options{
		PublicIPURL: "http://203.0.113.1/", LatencyTargets: []string{"192.0.2.1:443", "192.0.2.2:443"},
	})
	require.NoError(t, err)
	assert.True(t, rep.Offline())
	assert.Len(t, warnings, 3)
	assert.Equal(t, "network unreachable", rep.Latency[0].Error)
	assert.Len(t, rep.Interfaces, 2, "local parts are still there")
}

func TestPublicIPWrongAnswer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "<html>not an ip</html>")
	}))
	defer srv.Close()
	_, err := lookupPublicIP(context.Background(), (&net.Dialer{}).DialContext, "ipv4", srv.URL, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "did not answer with an IP address")
}

func TestUnreachable(t *testing.T) {
	assert.True(t, Unreachable(&net.OpError{Op: "dial", Err: os.NewSyscallError("connect", syscall.ENETUNREACH)}))
	assert.True(t, Unreachable(fmt.Errorf("get: %w", &net.DNSError{Err: "i/o timeout", IsTimeout: true})))
	assert.False(t, Unreachable(&net.DNSError{Err: "server misbehaving", IsTemporary: true}), "SERVFAIL: the domain may be broken")
	assert.False(t, Unreachable(&net.DNSError{Err: "no such host", IsNotFound: true}))
	assert.False(t, Unreachable(&net.OpError{Op: "dial", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}))
	assert.False(t, Unreachable(nil))
}

func TestSystemInterfacesHasLoopback(t *testing.T) {
	// Read-only: lists this machine's interfaces. Every Linux host has lo.
	raw, err := SystemInterfaces()
	require.NoError(t, err)
	var found bool
	for _, r := range raw {
		if r.Loopback {
			found = true
		}
	}
	assert.True(t, found)
}

// routeRoot is a filesystem root holding only the given route tables
// ("" leaves a file out).
func routeRoot(t *testing.T, route, route6 string) platform.FS {
	t.Helper()
	root := t.TempDir()
	for name, body := range map[string]string{"/proc/net/route": route, "/proc/net/ipv6_route": route6} {
		if body == "" {
			continue
		}
		p := filepath.Join(root, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
	}
	return platform.OSFS{Root: root}
}

const lanOnlyRoute = "Iface\tDestination\tGateway\tFlags\tRefCnt\tUse\tMetric\tMask\tMTU\tWindow\tIRTT\n" +
	"eth0\t0001A8C0\t00000000\t0001\t0\t0\t100\t00FFFFFF\t0\t0\t0\n"

func TestHasDefaultRoute(t *testing.T) {
	has, known := HasDefaultRoute(routeRoot(t, routeFixture, ""))
	assert.True(t, known)
	assert.True(t, has)

	has, known = HasDefaultRoute(routeRoot(t, lanOnlyRoute, ipv6RouteFixture))
	assert.True(t, known)
	assert.True(t, has, "the IPv6 default via fe80::1 counts")

	// Only the lo "unreachable" IPv6 default: no default route at all.
	loOnly := "00000000000000000000000000000000 00 00000000000000000000000000000000 00 00000000000000000000000000000000 ffffffff 00000001 00000000 00200200 lo\n"
	has, known = HasDefaultRoute(routeRoot(t, lanOnlyRoute, loOnly))
	assert.True(t, known)
	assert.False(t, has)

	// A VPN default without a gateway (default dev wg0) still counts.
	wg := lanOnlyRoute + "wg0\t00000000\t00000000\t0001\t0\t0\t0\t00000000\t0\t0\t0\n"
	has, _ = HasDefaultRoute(routeRoot(t, wg, ""))
	assert.True(t, has)

	_, known = HasDefaultRoute(routeRoot(t, "", ""))
	assert.False(t, known)
}

func TestNoNetwork(t *testing.T) {
	servfail := fmt.Errorf("dial tcp: lookup example.com on 127.0.0.53:53: %w", &net.DNSError{Err: "server misbehaving", IsTemporary: true})
	refused := &net.OpError{Op: "dial", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
	nxdomain := &net.DNSError{Err: "no such host", IsNotFound: true}
	unreach := &net.OpError{Op: "dial", Err: os.NewSyscallError("connect", syscall.ENETUNREACH)}

	offline := routeRoot(t, lanOnlyRoute, "")
	online := routeRoot(t, routeFixture, "")
	unknown := routeRoot(t, "", "")

	assert.True(t, NoNetwork(offline, servfail), "SERVFAIL from the stub with no default route: offline")
	assert.False(t, NoNetwork(online, servfail), "with a default route a SERVFAIL is a broken domain")
	assert.False(t, NoNetwork(unknown, servfail), "unknown routes: do not guess")
	assert.False(t, NoNetwork(offline, refused), "something answered")
	assert.False(t, NoNetwork(offline, nxdomain))
	assert.True(t, NoNetwork(online, unreach))
	assert.True(t, NoNetwork(offline, context.DeadlineExceeded))
	assert.False(t, NoNetwork(online, nil))
}

func TestPrivateTarget(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "::1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.169.254",
		"fe80::1", "fd00::1", "0.0.0.0", "::", "::ffff:127.0.0.1"} {
		assert.True(t, PrivateTarget(netip.MustParseAddr(s)), s)
	}
	for _, s := range []string{"1.1.1.1", "8.8.8.8", "2606:4700::1111", "203.0.113.7"} {
		assert.False(t, PrivateTarget(netip.MustParseAddr(s)), s)
	}
}
