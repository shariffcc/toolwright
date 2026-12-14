package httpcheck

import (
	"context"
	"crypto/x509"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func check(t *testing.T, d Deps, raw string, opts Options) (Result, []string, error) {
	t.Helper()
	u, warnings, err := ParseURL(raw)
	require.NoError(t, err)
	if opts.UserAgent == "" {
		opts.UserAgent = "toolwright/test"
	}
	res, w, err := Check(context.Background(), d, u, opts)
	return res, append(warnings, w...), err
}

func TestParseURL(t *testing.T) {
	u, w, err := ParseURL("example.com/path#frag")
	require.NoError(t, err)
	assert.Equal(t, "https://example.com/path", u.String())
	assert.Empty(t, w)

	u, w, err = ParseURL("http://user:secret@example.com/?q=1")
	require.NoError(t, err)
	assert.Equal(t, "http://example.com/?q=1", u.String(), "credentials are removed")
	require.Len(t, w, 1)
	assert.NotContains(t, w[0], "secret")

	for _, bad := range []string{"ftp://example.com", "http://", "https://exa mple.com"} {
		_, _, err := ParseURL(bad)
		assert.Error(t, err, bad)
	}
}

func TestRedirectChainAndHeaders(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Never cookies or credentials, and always our User-Agent.
		assert.Empty(t, r.Header.Get("Cookie"))
		assert.Empty(t, r.Header.Get("Authorization"))
		assert.Equal(t, "toolwright/test", r.Header.Get("User-Agent"))
		switch r.URL.Path {
		case "/start":
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "abc"})
			w.Header().Set("Location", "/middle")
			w.WriteHeader(http.StatusMovedPermanently)
		case "/middle":
			w.Header().Set("Location", srv.URL+"/end")
			w.WriteHeader(http.StatusFound)
		case "/end":
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Server", "test")
			w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			fmt.Fprint(w, strings.Repeat("x", 1234))
		}
	}))
	defer srv.Close()

	res, warnings, err := check(t, Deps{}, srv.URL+"/start", Options{})
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, res.Status)
	assert.False(t, res.Failed())
	assert.Equal(t, srv.URL+"/end", res.FinalURL)
	require.Len(t, res.Redirects, 2)
	assert.Equal(t, Hop{URL: srv.URL + "/start", Status: 301, Location: srv.URL + "/middle"}, res.Redirects[0])
	assert.Equal(t, 302, res.Redirects[1].Status)
	assert.Equal(t, int64(1234), res.BodyBytes)
	assert.Equal(t, "text/html", res.Headers.ContentType)
	assert.Equal(t, "test", res.Headers.Server)
	assert.Nil(t, res.TLS)
	require.NotNil(t, res.Timing)
	// Loopback phases can round to 0.0 ms; only the order is certain.
	assert.GreaterOrEqual(t, res.Timing.TotalMs, res.Timing.TTFBMs)
	assert.GreaterOrEqual(t, res.Timing.TTFBMs, res.Timing.ConnectMs)

	byName := map[string]SecurityHeader{}
	for _, h := range res.Security {
		byName[h.Name] = h
	}
	assert.False(t, byName["Strict-Transport-Security"].Applies, "HSTS does not apply to http://")
	assert.True(t, byName["X-Frame-Options"].Present, "CSP frame-ancestors counts")
	assert.True(t, byName["X-Content-Type-Options"].Present)
	assert.Equal(t, []string{"missing security headers: Referrer-Policy, Permissions-Policy"}, warnings)
}

func TestTooManyRedirects(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, r.URL.Path+"x", http.StatusFound)
	}))
	defer srv.Close()
	res, _, err := check(t, Deps{}, srv.URL+"/", Options{})
	require.Error(t, err)
	assert.Contains(t, res.Error, "stopped after 10 redirects")
	assert.Len(t, res.Redirects, 11)
	assert.True(t, res.Failed())
}

func TestStatus404Fails(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	res, _, err := check(t, Deps{}, srv.URL, Options{})
	require.NoError(t, err)
	assert.Equal(t, 404, res.Status)
	assert.True(t, res.Failed())
}

func TestHEADAndBodyCap(t *testing.T) {
	var methods []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method)
		fmt.Fprint(w, strings.Repeat("y", 500))
	}))
	defer srv.Close()

	res, _, err := check(t, Deps{}, srv.URL, Options{Method: "head"})
	require.NoError(t, err)
	assert.Equal(t, "HEAD", res.Method)
	assert.Zero(t, res.BodyBytes)

	res, _, err = check(t, Deps{}, srv.URL, Options{MaxBody: 100})
	require.NoError(t, err)
	assert.Equal(t, int64(100), res.BodyBytes)
	assert.True(t, res.BodyTruncated)
	assert.Equal(t, []string{"HEAD", "GET"}, methods)

	_, _, err = check(t, Deps{}, srv.URL, Options{Method: "POST"})
	assert.Error(t, err)
}

func TestTLS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Strict-Transport-Security", "max-age=63072000")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	// Untrusted certificate: the request fails, and nothing is reported as a response.
	res, _, err := check(t, Deps{}, srv.URL, Options{})
	require.Error(t, err)
	assert.Contains(t, res.Error, "certificate")
	assert.NotContains(t, res.Error, srv.URL, "the URL is not repeated in the error")

	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	res, warnings, err := check(t, Deps{RootCAs: pool}, srv.URL, Options{})
	require.NoError(t, err)
	require.NotNil(t, res.TLS)
	assert.True(t, res.TLS.Verified)
	assert.Contains(t, res.TLS.Version, "TLS 1.")
	assert.Positive(t, res.TLS.DaysLeft)
	assert.GreaterOrEqual(t, res.Timing.TTFBMs, res.Timing.TLSMs)
	assert.True(t, res.Security[0].Present)
	assert.NotContains(t, strings.Join(warnings, " "), "Strict-Transport-Security")

	res, warnings, err = check(t, Deps{}, srv.URL, Options{Insecure: true})
	require.NoError(t, err)
	assert.False(t, res.TLS.Verified)
	assert.Contains(t, warnings, "--insecure: the certificate was not verified")
}

func TestRefusedConnectionFails(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close() // nothing listens there any more
	res, _, err := check(t, Deps{}, url, Options{})
	require.Error(t, err)
	assert.Contains(t, res.Error, "refused")
	assert.Zero(t, res.Status)
}

func TestParseURLErrorHidesTheURL(t *testing.T) {
	_, _, err := ParseURL("http://alice:s3cret@exa mple.com/")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "s3cret")
	assert.NotContains(t, err.Error(), "alice")
}

func TestInvalidRedirectLocationIsHidden(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "http://bob:pa55@exa mple.com/?token=t0k")
		w.WriteHeader(http.StatusFound)
	}))
	defer srv.Close()
	res, _, err := check(t, Deps{}, srv.URL, Options{})
	require.Error(t, err)
	require.Len(t, res.Redirects, 1)
	assert.Equal(t, InvalidLocation, res.Redirects[0].Location)
	for _, secret := range []string{"pa55", "bob", "t0k"} {
		assert.NotContains(t, res.Error, secret)
	}
}

// blockPrivate is the guard the MCP tool uses (simplified for the test).
func blockPrivate(ip netip.Addr) error {
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() {
		return fmt.Errorf("%w to %s", ErrBlocked, ip)
	}
	return nil
}

func TestGuardBlocksPrivateTargets(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer srv.Close()

	// Blocked: a literal loopback address.
	_, _, err := check(t, Deps{Guard: blockPrivate}, srv.URL, Options{})
	require.ErrorIs(t, err, ErrBlocked)

	// Allowed without the guard (the CLI path).
	res, _, err := check(t, Deps{}, srv.URL, Options{})
	require.NoError(t, err)
	assert.Equal(t, 200, res.Status)

	// A public-looking name that resolves to 127.0.0.1 is still blocked:
	// the check is on the resolved address, not the name.
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	lookups := 0
	fakeDNS := func(_ context.Context, _, host string) ([]netip.Addr, error) {
		lookups++
		assert.Equal(t, "rebind.example", host)
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	_, _, err = check(t, Deps{Guard: blockPrivate, LookupIP: fakeDNS}, "http://rebind.example:"+port+"/", Options{})
	require.ErrorIs(t, err, ErrBlocked)
	assert.Equal(t, 1, lookups)

	// With a guard that allows it, the checked address is dialed directly.
	allowAll := func(netip.Addr) error { return nil }
	res, _, err = check(t, Deps{Guard: allowAll, LookupIP: fakeDNS}, "http://rebind.example:"+port+"/", Options{})
	require.NoError(t, err)
	assert.Equal(t, 200, res.Status)
}

func TestGuardAppliesToRedirects(t *testing.T) {
	// The inner server listens on 127.0.0.2 (all of 127/8 is local on
	// Linux); the guard refuses only that address.
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.2:0")
	if err != nil {
		t.Skip("cannot listen on 127.0.0.2:", err)
	}
	inner := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	_ = inner.Listener.Close()
	inner.Listener = ln
	inner.Start()
	defer inner.Close()
	outer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, inner.URL+"/", http.StatusFound)
	}))
	defer outer.Close()

	guard := func(ip netip.Addr) error {
		if ip == netip.MustParseAddr("127.0.0.2") {
			return fmt.Errorf("%w to %s", ErrBlocked, ip)
		}
		return nil
	}
	res, _, err := check(t, Deps{Guard: guard}, outer.URL, Options{})
	require.ErrorIs(t, err, ErrBlocked, "redirects go through the same guarded dialer")
	assert.Len(t, res.Redirects, 1)
	assert.Zero(t, res.Status)
}
