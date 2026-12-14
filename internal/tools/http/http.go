// Package httpcheck requests one URL the way a careful client would and
// reports what happened: each redirect, the final status, timings, TLS
// details, key headers and which security headers are present. It never
// returns the body (only its size) and never sends cookies or credentials.
package httpcheck

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Defaults applied when an Options field is zero.
const (
	DefaultTimeout      = 10 * time.Second
	DefaultMaxRedirects = 10
	// DefaultMaxBody is how much of the body is read to measure it.
	// Beyond it the size is reported as "at least".
	DefaultMaxBody = 10 << 20
)

// Hop is one redirect response.
type Hop struct {
	URL      string `json:"url"`
	Status   int    `json:"status"`
	Location string `json:"location"` // resolved against URL
}

// Timing of the final request, in milliseconds since it started. A phase
// that did not happen (DNS for an IP address, TLS for http://) is 0.
type Timing struct {
	DNSMs     float64 `json:"dns_ms"`
	ConnectMs float64 `json:"connect_ms"`
	TLSMs     float64 `json:"tls_ms"`
	TTFBMs    float64 `json:"ttfb_ms"` // time to first byte of the response
	TotalMs   float64 `json:"total_ms"`
}

// TLSInfo describes the final connection's TLS session.
type TLSInfo struct {
	Version  string    `json:"version"` // "TLS 1.3"
	Subject  string    `json:"subject"`
	Issuer   string    `json:"issuer"`
	NotAfter time.Time `json:"not_after"`
	DaysLeft int       `json:"days_left"`
	Verified bool      `json:"verified"` // false with --insecure
}

// KeyHeaders are the response headers worth a glance.
type KeyHeaders struct {
	Server        string `json:"server,omitempty"`
	ContentType   string `json:"content_type,omitempty"`
	CacheControl  string `json:"cache_control,omitempty"`
	ContentLength string `json:"content_length,omitempty"`
}

// SecurityHeader is one security header of the final response.
type SecurityHeader struct {
	Name    string `json:"name"`
	Present bool   `json:"present"`
	Value   string `json:"value,omitempty"`
	// Applies is false for HSTS on a plain http:// response, where
	// browsers ignore it; such a header is never reported as missing.
	Applies bool `json:"applies"`
}

// Result is the outcome of Check.
type Result struct {
	URL       string           `json:"url"` // as requested (credentials removed)
	Method    string           `json:"method"`
	FinalURL  string           `json:"final_url"`
	Status    int              `json:"status"` // 0 when no response arrived
	Proto     string           `json:"proto,omitempty"`
	Redirects []Hop            `json:"redirects"`
	Timing    *Timing          `json:"timing"`
	TLS       *TLSInfo         `json:"tls"`
	Headers   KeyHeaders       `json:"headers"`
	Security  []SecurityHeader `json:"security"`
	BodyBytes int64            `json:"body_bytes"`
	// BodyTruncated: the body is larger than BodyBytes; counting stopped.
	BodyTruncated bool   `json:"body_truncated,omitempty"`
	Error         string `json:"error,omitempty"` // the request failed
}

// Failed reports whether the check fails: no response, or status ≥ 400.
func (r Result) Failed() bool { return r.Error != "" || r.Status >= 400 }

// Options tune Check.
type Options struct {
	Method       string        // GET (default) or HEAD
	Insecure     bool          // skip certificate verification (never the default)
	Timeout      time.Duration // whole check, redirects included; 0 = DefaultTimeout
	MaxRedirects int           // 0 = DefaultMaxRedirects
	MaxBody      int64         // 0 = DefaultMaxBody
	UserAgent    string
}

// InvalidLocation replaces a redirect Location that does not parse.
const InvalidLocation = "(invalid location)"

// ErrBlocked is returned (wrapped) when Deps.Guard refuses an address.
var ErrBlocked = errors.New("refusing to connect")

// Deps lets tests trust their own TLS certificate, and lets the MCP tool
// restrict where requests may go.
type Deps struct {
	RootCAs *x509.CertPool // nil = the system roots
	// Guard, when set, is asked about every IP address before tw connects
	// to it (redirects included); an error refuses the connection. tw
	// resolves the name itself, checks every address, and dials the
	// checked address, so a name cannot resolve to something else
	// between the check and the connect (DNS rebinding).
	Guard func(netip.Addr) error
	// LookupIP resolves host names when Guard is set; nil means
	// net.DefaultResolver. Tests use it to fake DNS.
	LookupIP func(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// ParseURL accepts http:// and https:// URLs; a bare host gets https://.
// Credentials in the URL are removed (tw never sends them) and reported
// in the returned warning; the fragment is dropped (it is never sent).
func ParseURL(raw string) (*url.URL, []string, error) {
	raw = strings.TrimSpace(raw)
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		// *url.Error quotes the whole URL, credentials included: keep
		// only the parser's reason.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, nil, fmt.Errorf("not a valid URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, nil, fmt.Errorf("only http:// and https:// URLs are supported (got %s://)", u.Scheme)
	}
	if u.Hostname() == "" {
		return nil, nil, errors.New("the URL has no host")
	}
	var warnings []string
	if u.User != nil {
		u.User = nil
		warnings = append(warnings, "the credentials in the URL were not sent (tw never sends credentials)")
	}
	u.Fragment, u.RawFragment = "", ""
	return u, warnings, nil
}

// Check requests u, following redirects by hand. The returned error is
// the request failure (also in Result.Error), so a caller can tell "no
// network" from "the server is broken"; the Result is filled either way.
func Check(ctx context.Context, d Deps, u *url.URL, opts Options) (Result, []string, error) {
	method := strings.ToUpper(opts.Method)
	if method == "" {
		method = http.MethodGet
	}
	if method != http.MethodGet && method != http.MethodHead {
		return Result{}, nil, fmt.Errorf("method must be GET or HEAD, not %s", opts.Method)
	}
	timeout := cmpDefault(opts.Timeout, DefaultTimeout)
	maxRedirects := cmpDefault(opts.MaxRedirects, DefaultMaxRedirects)
	maxBody := cmpDefault(opts.MaxBody, DefaultMaxBody)

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	transport := newTransport(d, opts.Insecure)
	defer transport.CloseIdleConnections()

	res := Result{URL: u.String(), Method: method, Redirects: []Hop{}, Security: []SecurityHeader{}}
	var warnings []string
	cur := u
	for hop := 0; ; hop++ {
		res.FinalURL = cur.String()
		resp, timing, err := do(ctx, transport, method, cur, opts.UserAgent)
		if err != nil {
			res.Error = err.Error()
			return res, warnings, err
		}
		loc := resp.Header.Get("Location")
		if isRedirect(resp.StatusCode) && loc != "" {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
			_ = resp.Body.Close()       // read-only body: a close error changes nothing
			next, err := cur.Parse(loc) // resolves relative locations
			if err != nil {
				// The location is unusable. Show none of it: it may hold
				// credentials or a token, and MCP redaction only
				// recognizes URLs that parse.
				loc = InvalidLocation
				err = errors.New("the redirect location is not a valid URL")
			}
			if err == nil && next.Scheme != "http" && next.Scheme != "https" {
				err = fmt.Errorf("redirect to unsupported scheme %s://", next.Scheme)
			}
			if err == nil && hop+1 > maxRedirects {
				err = fmt.Errorf("stopped after %d redirects", maxRedirects)
			}
			// The location is listed resolved (absolute, credentials
			// removed), so a relative "/next?token=..." is still a full
			// URL that MCP's redaction recognizes.
			hopEntry := Hop{URL: cur.String(), Status: resp.StatusCode, Location: loc}
			if next != nil {
				shown := *next
				shown.User = nil
				hopEntry.Location = shown.String()
			}
			res.Redirects = append(res.Redirects, hopEntry)
			if err != nil {
				res.Status = resp.StatusCode
				res.Error = err.Error()
				return res, warnings, err
			}
			if next.User != nil {
				next.User = nil // a redirect must not make tw send credentials either
				warnings = append(warnings, "a redirect location held credentials; they were not sent")
			}
			next.Fragment, next.RawFragment = "", ""
			cur = next
			continue
		}

		// The final response.
		res.Status, res.Proto = resp.StatusCode, resp.Proto
		n, err := io.Copy(io.Discard, io.LimitReader(resp.Body, maxBody+1))
		_ = resp.Body.Close() // read-only body: a close error changes nothing
		timing.finish()
		if n > maxBody {
			n, res.BodyTruncated = maxBody, true
		}
		res.BodyBytes = n
		res.Timing = timing.result()
		if err != nil {
			warnings = append(warnings, "reading the body: "+err.Error())
		}
		res.TLS = tlsInfo(resp.TLS, opts.Insecure)
		res.Headers = KeyHeaders{
			Server:        resp.Header.Get("Server"),
			ContentType:   resp.Header.Get("Content-Type"),
			CacheControl:  resp.Header.Get("Cache-Control"),
			ContentLength: resp.Header.Get("Content-Length"),
		}
		res.Security = securityHeaders(resp.Header, cur.Scheme == "https")
		if missing := missingHeaders(res.Security); len(missing) > 0 {
			warnings = append(warnings, "missing security headers: "+strings.Join(missing, ", "))
		}
		if opts.Insecure && cur.Scheme == "https" {
			warnings = append(warnings, "--insecure: the certificate was not verified")
		}
		return res, warnings, nil
	}
}

func cmpDefault[T int | int64 | time.Duration](v, def T) T {
	if v <= 0 {
		return def
	}
	return v
}

func isRedirect(code int) bool {
	switch code {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}
	return false
}

// newTransport builds the transport. Requests go straight to its
// RoundTrip, not through an http.Client: a client would follow redirects
// (Check does it by hand), could keep cookies, and on a Location header
// that does not parse returns an error quoting it, credentials included.
// No proxy is used (timings and TLS are the server's own), and every
// request opens a new connection, so the final request's timings include
// DNS, connect and TLS.
func newTransport(d Deps, insecure bool) *http.Transport {
	return &http.Transport{
		Proxy:       nil,
		DialContext: dialer(d),
		TLSClientConfig: &tls.Config{
			RootCAs:            d.RootCAs,
			InsecureSkipVerify: insecure, //nolint:gosec // G402: only with --insecure, which the user typed
			MinVersion:         tls.VersionTLS12,
		},
		DisableKeepAlives: true,
		// A custom TLSClientConfig turns HTTP/2 off unless asked for.
		ForceAttemptHTTP2: true,
	}
}

// dialer is a plain net.Dialer, or with Deps.Guard one that checks every
// address before connecting.
func dialer(d Deps) func(ctx context.Context, network, addr string) (net.Conn, error) {
	if d.Guard == nil {
		return (&net.Dialer{}).DialContext
	}
	lookup := d.LookupIP
	if lookup == nil {
		lookup = net.DefaultResolver.LookupNetIP
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		var ips []netip.Addr
		if ip, err := netip.ParseAddr(host); err == nil {
			ips = []netip.Addr{ip}
		} else {
			ipNet := "ip"
			if network == "tcp4" || network == "tcp6" {
				ipNet = "ip" + network[3:]
			}
			if ips, err = lookup(ctx, ipNet, host); err != nil {
				return nil, err
			}
		}
		// Every address must pass, not just the first: a name that
		// resolves to one public and one private address is refused.
		for _, ip := range ips {
			if err := d.Guard(ip.Unmap()); err != nil {
				return nil, err
			}
		}
		var lastErr error
		for _, ip := range ips {
			// Dial the checked IP literal: no second lookup happens.
			conn, err := (&net.Dialer{}).DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
			if err == nil {
				return conn, nil
			}
			lastErr = err
		}
		if lastErr == nil {
			lastErr = fmt.Errorf("%s has no address", host)
		}
		return nil, lastErr
	}
}

// do sends one request with a fresh header set and a trace.
func do(ctx context.Context, transport http.RoundTripper, method string, u *url.URL, ua string) (*http.Response, *tracer, error) {
	t := &tracer{start: time.Now()}
	ctx = httptrace.WithClientTrace(ctx, t.trace())
	req, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("User-Agent", ua)
	req.Header.Set("Accept", "*/*")
	resp, err := transport.RoundTrip(req)
	if err != nil {
		return nil, nil, unwrapURLError(err)
	}
	return resp, t, nil
}

// unwrapURLError drops the `Get "https://...": ` prefix of *url.Error: the
// URL is already in the result, and it may hold a query string.
func unwrapURLError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// tracer records when each phase happened. The callbacks can run on other
// goroutines (dual-stack dialing tries IPv4 and IPv6 at once), so a mutex
// guards the fields.
type tracer struct {
	mu                  sync.Mutex
	start               time.Time
	dnsStart, dnsDone   time.Time
	connStart, connDone time.Time
	tlsStart, tlsDone   time.Time
	firstByte, end      time.Time
}

func (t *tracer) set(field *time.Time, keepFirst bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if keepFirst && !field.IsZero() {
		return
	}
	*field = time.Now()
}

func (t *tracer) trace() *httptrace.ClientTrace {
	return &httptrace.ClientTrace{
		DNSStart:     func(httptrace.DNSStartInfo) { t.set(&t.dnsStart, true) },
		DNSDone:      func(httptrace.DNSDoneInfo) { t.set(&t.dnsDone, false) },
		ConnectStart: func(string, string) { t.set(&t.connStart, true) },
		ConnectDone: func(_, _ string, err error) {
			if err == nil {
				t.set(&t.connDone, true)
			}
		},
		TLSHandshakeStart:    func() { t.set(&t.tlsStart, true) },
		TLSHandshakeDone:     func(tls.ConnectionState, error) { t.set(&t.tlsDone, false) },
		GotFirstResponseByte: func() { t.set(&t.firstByte, true) },
	}
}

func (t *tracer) finish() { t.set(&t.end, false) }

func (t *tracer) result() *Timing {
	t.mu.Lock()
	defer t.mu.Unlock()
	span := func(from, to time.Time) float64 {
		if from.IsZero() || to.IsZero() {
			return 0
		}
		return ms(to.Sub(from))
	}
	return &Timing{
		DNSMs:     span(t.dnsStart, t.dnsDone),
		ConnectMs: span(t.connStart, t.connDone),
		TLSMs:     span(t.tlsStart, t.tlsDone),
		TTFBMs:    span(t.start, t.firstByte),
		TotalMs:   span(t.start, t.end),
	}
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()/100) / 10 }

// tlsInfo summarizes the server certificate (the first in the chain).
func tlsInfo(cs *tls.ConnectionState, insecure bool) *TLSInfo {
	if cs == nil || len(cs.PeerCertificates) == 0 {
		return nil
	}
	leaf := cs.PeerCertificates[0]
	return &TLSInfo{
		Version:  tls.VersionName(cs.Version),
		Subject:  leaf.Subject.CommonName,
		Issuer:   leaf.Issuer.CommonName,
		NotAfter: leaf.NotAfter.UTC(),
		DaysLeft: int(math.Floor(time.Until(leaf.NotAfter).Hours() / 24)),
		Verified: !insecure,
	}
}

// securityHeaders reports the headers of PLAN.md §5.2, in that order.
func securityHeaders(h http.Header, https bool) []SecurityHeader {
	csp := h.Get("Content-Security-Policy")
	frame := SecurityHeader{Name: "X-Frame-Options", Applies: true}
	if v := h.Get("X-Frame-Options"); v != "" {
		frame.Present, frame.Value = true, v
	} else if strings.Contains(strings.ToLower(csp), "frame-ancestors") {
		frame.Present, frame.Value = true, "(CSP frame-ancestors)"
	}
	one := func(name string, applies bool) SecurityHeader {
		v := h.Get(name)
		return SecurityHeader{Name: name, Present: v != "", Value: v, Applies: applies}
	}
	return []SecurityHeader{
		one("Strict-Transport-Security", https),
		one("Content-Security-Policy", true),
		frame,
		one("X-Content-Type-Options", true),
		one("Referrer-Policy", true),
		one("Permissions-Policy", true),
	}
}

func missingHeaders(hs []SecurityHeader) []string {
	var out []string
	for _, h := range hs {
		if h.Applies && !h.Present {
			out = append(out, h.Name)
		}
	}
	return out
}
