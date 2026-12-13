// Package ssl inspects the TLS certificates served by remote hosts: issuer,
// validity window, days left, SANs, chain validity and negotiated TLS version.
// It only connects and reads; it never changes anything.
package ssl

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"math"
	"net"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"
)

// Defaults applied when an Options field is zero.
const (
	DefaultWarnDays    = 14
	DefaultTimeout     = 10 * time.Second
	DefaultConcurrency = 8
)

// Status of one certificate check.
type Status string

// Certificate statuses. Anything other than StatusOK makes Report.Failed true.
const (
	StatusOK       Status = "ok"
	StatusExpiring Status = "expiring" // valid, but fewer than WarnDays days left
	StatusExpired  Status = "expired"  // NotAfter is in the past
	StatusInvalid  Status = "invalid"  // untrusted chain, wrong host name, not yet valid
	StatusError    Status = "error"    // could not connect or complete the handshake
)

// Cert is the result for one target.
//
// `omitzero` (Go 1.24+) leaves a field out of the JSON when it holds its zero
// value. That matters for time.Time: without it an "error" row would print
// "0001-01-01T00:00:00Z" for dates we never learned.
type Cert struct {
	Domain     string    `json:"domain"`  // the target as the user typed it
	Address    string    `json:"address"` // host:port that was dialled
	Status     Status    `json:"status"`
	Error      string    `json:"error,omitempty"` // connect/handshake failure
	Subject    string    `json:"subject,omitempty"`
	Issuer     string    `json:"issuer,omitempty"`
	NotBefore  time.Time `json:"not_before,omitzero"`
	NotAfter   time.Time `json:"not_after,omitzero"`
	DaysLeft   int       `json:"days_left"` // floor; negative once expired
	SANs       []string  `json:"sans,omitempty"`
	ChainValid bool      `json:"chain_valid"`
	ChainError string    `json:"chain_error,omitempty"`
	TLSVersion string    `json:"tls_version,omitempty"` // "TLS 1.3"
	Serial     string    `json:"serial,omitempty"`      // hex
}

// Report is the result of Check.
type Report struct {
	Certificates []Cert         `json:"certificates"`
	Counts       map[Status]int `json:"counts"`
	WarnDays     int            `json:"warn_days"`
}

// Failed reports whether any certificate is not StatusOK.
func (r Report) Failed() bool {
	for _, c := range r.Certificates {
		if c.Status != StatusOK {
			return true
		}
	}
	return false
}

// Options tune Check. Zero Timeout/Concurrency mean "use the default".
// WarnDays is taken literally (0 means only expired certificates fail, as
// config's ssl.warn_days = 0 allows); only a negative value means default.
type Options struct {
	WarnDays    int           // StatusExpiring below this many days; <0 → DefaultWarnDays
	Timeout     time.Duration // per target, dial + handshake; 0 → DefaultTimeout
	Concurrency int           // targets checked at once; 0 → DefaultConcurrency
}

func (o Options) withDefaults() Options {
	if o.WarnDays < 0 {
		o.WarnDays = DefaultWarnDays
	}
	if o.Timeout <= 0 {
		o.Timeout = DefaultTimeout
	}
	if o.Concurrency <= 0 {
		o.Concurrency = DefaultConcurrency
	}
	return o
}

// Deps are the outside world Check talks to. Every field may be nil.
type Deps struct {
	// Dial opens the TCP connection. nil → net.Dialer. Tests use it to route
	// "valid.test:443" to a local listener.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// Roots are the trusted CAs. nil → the system pool.
	Roots *x509.CertPool
	// Now is the clock used for expiry and verification. nil → time.Now.
	Now func() time.Time
}

func (d Deps) withDefaults() Deps {
	if d.Dial == nil {
		d.Dial = (&net.Dialer{}).DialContext
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	// Roots stays nil: x509.VerifyOptions treats nil Roots as "system pool".
	return d
}

// Check inspects every target and returns one Cert per target, in input order.
// Targets with the same Address are only contacted once.
func Check(ctx context.Context, d Deps, targets []Target, opts Options) Report {
	d = d.withDefaults()
	opts = opts.withDefaults()
	now := d.Now()

	// Dedupe: index of the first target with each address.
	unique := []Target{}
	firstIdx := map[string]int{}
	for _, t := range targets {
		if _, seen := firstIdx[t.Address]; !seen {
			firstIdx[t.Address] = len(unique)
			unique = append(unique, t)
		}
	}

	results := make([]Cert, len(unique))
	// A plain errgroup.Group (not WithContext): one failing host must not
	// cancel the others. SetLimit caps how many goroutines run at once;
	// g.Go blocks until a slot is free.
	var g errgroup.Group
	g.SetLimit(opts.Concurrency)
	for i, t := range unique {
		g.Go(func() error {
			// Each goroutine writes only its own index, so no mutex is needed.
			results[i] = checkOne(ctx, d, t, opts, now)
			return nil
		})
	}
	_ = g.Wait() // workers never return an error

	r := Report{
		Certificates: make([]Cert, 0, len(targets)),
		Counts:       map[Status]int{},
		WarnDays:     opts.WarnDays,
	}
	for _, t := range targets {
		c := results[firstIdx[t.Address]]
		c.Domain = t.Input // duplicates share the result but keep their own label
		r.Certificates = append(r.Certificates, c)
		r.Counts[c.Status]++
	}
	return r
}

func checkOne(ctx context.Context, d Deps, t Target, opts Options, now time.Time) Cert {
	c := Cert{Domain: t.Input, Address: t.Address}
	fail := func(err error) Cert {
		c.Status, c.Error = StatusError, err.Error()
		return c
	}
	// Bail out early if the whole run was cancelled while we waited for a slot.
	if err := ctx.Err(); err != nil {
		return fail(err)
	}

	ctx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()

	raw, err := d.Dial(ctx, "tcp", t.Address)
	if err != nil {
		return fail(err)
	}
	defer func() { _ = raw.Close() }()

	cfg := &tls.Config{
		// We verify by hand below, so expired, self-signed and wrong-host
		// certificates can still be read and reported instead of failing the
		// handshake with a bare error.
		InsecureSkipVerify: true, //nolint:gosec // G402: chain and host are verified manually with x509.Verify below
		MinVersion:         tls.VersionTLS12,
	}
	// SNI must be a DNS name; for IP literals we send none.
	if net.ParseIP(t.Host) == nil {
		cfg.ServerName = t.Host
	}
	conn := tls.Client(raw, cfg)
	if err := conn.HandshakeContext(ctx); err != nil {
		return fail(err)
	}

	state := conn.ConnectionState()
	if len(state.PeerCertificates) == 0 {
		return fail(errors.New("server sent no certificate"))
	}
	leaf := state.PeerCertificates[0]

	c.TLSVersion = tls.VersionName(state.Version)
	c.Subject = leaf.Subject.CommonName
	c.Issuer = issuerName(leaf)
	c.NotBefore, c.NotAfter = leaf.NotBefore, leaf.NotAfter
	c.DaysLeft = daysLeft(now, leaf.NotAfter)
	c.Serial = leaf.SerialNumber.Text(16)
	c.SANs = append(c.SANs, leaf.DNSNames...)
	for _, ip := range leaf.IPAddresses {
		c.SANs = append(c.SANs, ip.String())
	}

	// The rest of the peer chain may contain intermediates the leaf needs.
	inter := x509.NewCertPool()
	for _, ic := range state.PeerCertificates[1:] {
		inter.AddCert(ic)
	}
	_, verr := leaf.Verify(x509.VerifyOptions{
		Roots:         d.Roots,
		Intermediates: inter,
		DNSName:       t.Host, // Verify also matches IP SANs when this is an IP
		CurrentTime:   now,
	})
	c.ChainValid = verr == nil
	if verr != nil {
		c.ChainError = verr.Error()
	}

	// Precedence: expired > invalid > expiring > ok (error returned above).
	switch {
	case now.After(leaf.NotAfter):
		c.Status = StatusExpired
	case !c.ChainValid:
		c.Status = StatusInvalid
	case c.DaysLeft < opts.WarnDays:
		c.Status = StatusExpiring
	default:
		c.Status = StatusOK
	}
	return c
}

// daysLeft is the whole number of days until notAfter, rounded down, so a
// certificate that expired an hour ago has -1 days left.
func daysLeft(now, notAfter time.Time) int {
	return int(math.Floor(notAfter.Sub(now).Hours() / 24))
}

// issuerName picks a short, human name for the issuing CA.
func issuerName(c *x509.Certificate) string {
	switch {
	case c.Issuer.CommonName != "":
		return c.Issuer.CommonName
	case len(c.Issuer.Organization) > 0:
		return strings.Join(c.Issuer.Organization, ", ")
	default:
		return c.Issuer.String()
	}
}
