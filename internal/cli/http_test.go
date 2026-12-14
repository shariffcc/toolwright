package cli

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/testutil"
	httpcheck "github.com/shariffcc/toolwright/internal/tools/http"
)

func httpSampleResult() httpcheck.Result {
	return httpcheck.Result{
		URL: "http://example.com/", Method: "GET", FinalURL: "https://www.example.com/",
		Status: 200, Proto: "HTTP/2.0",
		Redirects: []httpcheck.Hop{
			{URL: "http://example.com/", Status: 301, Location: "https://example.com/"},
			{URL: "https://example.com/", Status: 302, Location: "https://www.example.com/"},
		},
		Timing: &httpcheck.Timing{DNSMs: 12.1, ConnectMs: 20.4, TLSMs: 31.7, TTFBMs: 88.2, TotalMs: 95.6},
		TLS: &httpcheck.TLSInfo{
			Version: "TLS 1.3", Subject: "www.example.com", Issuer: "Example CA",
			NotAfter: time.Date(2027, 2, 22, 23, 59, 59, 0, time.UTC), DaysLeft: 70, Verified: true,
		},
		Headers: httpcheck.KeyHeaders{Server: "nginx", ContentType: "text/html; charset=utf-8", CacheControl: "max-age=600", ContentLength: "1256"},
		Security: []httpcheck.SecurityHeader{
			{Name: "Strict-Transport-Security", Present: true, Value: "max-age=63072000; includeSubDomains", Applies: true},
			{Name: "Content-Security-Policy", Applies: true},
			{Name: "X-Frame-Options", Present: true, Value: "DENY", Applies: true},
			{Name: "X-Content-Type-Options", Present: true, Value: "nosniff", Applies: true},
			{Name: "Referrer-Policy", Applies: true},
			{Name: "Permissions-Policy", Applies: true},
		},
		BodyBytes: 1256,
	}
}

func TestRenderHTTPGolden(t *testing.T) {
	r, buf := plainRenderer()
	renderHTTP(r, httpSampleResult())
	testutil.Golden(t, "http_plain", buf.Bytes())
	netJSONGolden(t, "http_json", httpSampleResult())
}

type httpEnvelope struct {
	OK    bool             `json:"ok"`
	Data  httpcheck.Result `json:"data"`
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Warnings []string `json:"warnings"`
}

func httpRunJSON(t *testing.T, args ...string) (int, httpEnvelope, string) {
	t.Helper()
	code, out, _ := run(t, append([]string{"http", "--json"}, args...)...)
	var env httpEnvelope
	require.NoError(t, json.Unmarshal([]byte(out), &env), out)
	return code, env, out
}

func TestHTTPOKAndNeverPrintsTheBody(t *testing.T) {
	isolate(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.True(t, strings.HasPrefix(r.Header.Get("User-Agent"), "toolwright/"))
		if r.URL.Path == "/" {
			http.Redirect(w, r, "/home", http.StatusMovedPermanently)
			return
		}
		fmt.Fprint(w, "SECRET-BODY-CONTENT")
	}))
	defer srv.Close()

	code, env, out := httpRunJSON(t, srv.URL)
	assert.Equal(t, apperr.ExitOK, code)
	assert.True(t, env.OK)
	assert.Equal(t, 200, env.Data.Status)
	assert.Len(t, env.Data.Redirects, 1)
	assert.Equal(t, int64(len("SECRET-BODY-CONTENT")), env.Data.BodyBytes)
	assert.NotContains(t, out, "SECRET-BODY-CONTENT")
	require.NotEmpty(t, env.Warnings)
	assert.Contains(t, env.Warnings[0], "missing security headers")

	code, plain, _ := run(t, "http", srv.URL, "--plain", "--method", "head")
	assert.Equal(t, apperr.ExitOK, code)
	assert.Contains(t, plain, "HEAD "+srv.URL)
	assert.NotContains(t, plain, "SECRET-BODY-CONTENT")
}

func TestHTTPErrorStatusExits3(t *testing.T) {
	isolate(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	code, env, _ := httpRunJSON(t, srv.URL)
	assert.Equal(t, apperr.ExitCheckFailed, code)
	assert.Equal(t, string(apperr.CodeCheckFailed), env.Error.Code)
	assert.Equal(t, "HTTP 503 Service Unavailable", env.Error.Message)
	assert.Equal(t, 503, env.Data.Status, "the result is still in data")
}

func TestHTTPRequestFailedExits3(t *testing.T) {
	isolate(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	code, env, _ := httpRunJSON(t, url)
	assert.Equal(t, apperr.ExitCheckFailed, code, "a refused connection is a failed check, not a missing network")
	assert.Contains(t, env.Error.Message, "request failed")
	assert.NotEmpty(t, env.Data.Error)
}

func TestHTTPUnreachableIsNetworkUnavailable(t *testing.T) {
	reqErr := fmt.Errorf("dial tcp: %w", os.NewSyscallError("connect", syscall.ENETUNREACH))
	err := httpCheckErr(httpcheck.Result{Error: "connect: network is unreachable"}, reqErr, platform.OSFS{Root: t.TempDir()})
	assert.Equal(t, apperr.CodeNetworkUnavailable, apperr.CodeOf(err))
	assert.Equal(t, apperr.ExitError, apperr.ExitCode(err))
}

func TestHTTPUsageErrors(t *testing.T) {
	isolate(t)
	for _, args := range [][]string{
		{"http"},
		{"http", "ftp://example.com"},
		{"http", "example.com", "--method", "POST"},
	} {
		code, _, _ := run(t, args...)
		assert.Equal(t, apperr.ExitUsage, code, args)
	}
}

func TestHTTPSpinnerShowsOnlyTheHost(t *testing.T) {
	assert.Equal(t, "requesting example.com:8443", httpSpinnerLabel("https://alice:s3cret@example.com:8443/p?token=t0k"))
	assert.Equal(t, "requesting", httpSpinnerLabel("http://alice:s3cret@exa mple.com/"))
}

func TestHTTPBadURLDoesNotEchoIt(t *testing.T) {
	isolate(t)
	code, _, stderr := run(t, "http", "http://alice:s3cret@exa mple.com/")
	assert.Equal(t, apperr.ExitUsage, code)
	assert.NotContains(t, stderr, "s3cret")
}

func TestHTTPInvalidRedirectLocationIsHidden(t *testing.T) {
	isolate(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "http://bob:pa55@exa mple.com/")
		w.WriteHeader(http.StatusFound)
	}))
	defer srv.Close()
	code, env, out := httpRunJSON(t, srv.URL)
	assert.Equal(t, apperr.ExitCheckFailed, code)
	require.Len(t, env.Data.Redirects, 1)
	assert.Equal(t, httpcheck.InvalidLocation, env.Data.Redirects[0].Location)
	assert.NotContains(t, out, "pa55")
}

// httpRouteFS is a root whose routing table has (or lacks) a default route.
func httpRouteFS(t *testing.T, withDefault bool) platform.FS {
	t.Helper()
	table := "Iface\tDestination\tGateway\tFlags\tRefCnt\tUse\tMetric\tMask\tMTU\tWindow\tIRTT\n" +
		"eth0\t0001A8C0\t00000000\t0001\t0\t0\t100\t00FFFFFF\t0\t0\t0\n"
	if withDefault {
		table += "eth0\t00000000\t0101A8C0\t0003\t0\t0\t100\t00000000\t0\t0\t0\n"
	}
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(root+"/proc/net", 0o755))
	require.NoError(t, os.WriteFile(root+"/proc/net/route", []byte(table), 0o644))
	return platform.OSFS{Root: root}
}

func TestHTTPOfflineStubSERVFAILIsNetworkUnavailable(t *testing.T) {
	// Offline behind systemd-resolved: the stub answers SERVFAIL.
	servfail := fmt.Errorf("dial tcp: lookup example.com on 127.0.0.53:53: %w", &net.DNSError{Err: "server misbehaving", IsTemporary: true})
	res := httpcheck.Result{Error: "lookup example.com on 127.0.0.53:53: server misbehaving"}

	err := httpCheckErr(res, servfail, httpRouteFS(t, false))
	assert.Equal(t, apperr.CodeNetworkUnavailable, apperr.CodeOf(err), "no default route: offline")
	assert.Equal(t, apperr.ExitError, apperr.ExitCode(err))

	err = httpCheckErr(res, servfail, httpRouteFS(t, true))
	assert.Equal(t, apperr.CodeCheckFailed, apperr.CodeOf(err), "with a default route it is the domain's DNS that is broken")
}
