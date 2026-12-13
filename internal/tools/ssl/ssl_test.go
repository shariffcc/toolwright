package ssl_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"math/big"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/tools/ssl"
)

// now is the fixed clock for every test. All certificate dates are relative
// to it, and Check gets it through Deps.Now, so results never depend on the
// real date. (The TLS handshake itself doesn't look at dates because the
// client skips built-in verification.)
var now = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

var serial atomic.Int64

// testCA is a certificate authority we create in memory.
type testCA struct {
	cert   *x509.Certificate
	key    *ecdsa.PrivateKey
	parent *testCA // nil for a root
}

// newCA makes a CA. With parent == nil it is a self-signed root; otherwise an
// intermediate signed by parent.
func newCA(t *testing.T, name string, parent *testCA) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial.Add(1)),
		Subject:      pkix.Name{CommonName: name, Organization: []string{"Toolwright Test"}},
		NotBefore:    now.AddDate(-1, 0, 0),
		NotAfter:     now.AddDate(5, 0, 0),
		// All three are needed for x509.Verify to accept this as a CA.
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	signer, signerKey := tmpl, key
	if parent != nil {
		signer, signerKey = parent.cert, parent.key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, signer, &key.PublicKey, signerKey)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	return &testCA{cert: cert, key: key, parent: parent}
}

func (ca *testCA) pool() *x509.CertPool {
	root := ca
	for root.parent != nil {
		root = root.parent
	}
	p := x509.NewCertPool()
	p.AddCert(root.cert)
	return p
}

// leaf issues a server certificate. The returned tls.Certificate carries the
// leaf plus any intermediates, which is what a real server sends.
func (ca *testCA) leaf(t *testing.T, names []string, notBefore, notAfter time.Time) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial.Add(1)),
		Subject:      pkix.Name{CommonName: names[0]},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	for _, n := range names {
		if ip := net.ParseIP(n); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, n)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	require.NoError(t, err)

	chain := [][]byte{der}
	for c := ca; c.parent != nil; c = c.parent {
		chain = append(chain, c.cert.Raw) // intermediates, never the root
	}
	return tls.Certificate{Certificate: chain, PrivateKey: key}
}

// listen opens a TCP listener on a random local port, closed at test end.
func listen(t *testing.T) net.Listener {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	return ln
}

// serveTLS starts a TLS server presenting cert and returns its address.
// It completes the handshake and hangs up; that's all Check needs.
func serveTLS(t *testing.T, cert tls.Certificate) string {
	t.Helper()
	ln := listen(t)
	tln := tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
	go func() {
		for {
			c, err := tln.Accept()
			if err != nil {
				return // listener closed by t.Cleanup
			}
			go func() {
				defer func() { _ = c.Close() }()
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				_ = c.(*tls.Conn).HandshakeContext(ctx) // Accept doesn't handshake by itself
			}()
		}
	}()
	return ln.Addr().String()
}

// serveSilent accepts connections but never speaks, to trigger timeouts.
func serveSilent(t *testing.T) string {
	t.Helper()
	ln := listen(t)
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				<-done
				_ = c.Close()
			}()
		}
	}()
	return ln.Addr().String()
}

// closedAddr returns an address nothing listens on (connection refused).
func closedAddr(t *testing.T) string {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().String()
	require.NoError(t, ln.Close())
	return addr
}

// router returns a Deps.Dial that sends fake host names like
// "valid.test:443" to real local addresses, so SNI and host-name checks see
// the fake name while the bytes go to 127.0.0.1.
func router(routes map[string]string) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if real, ok := routes[addr]; ok {
			addr = real
		}
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
}

func mustTargets(t *testing.T, in ...string) []ssl.Target {
	t.Helper()
	ts, err := ssl.ParseTargets(in)
	require.NoError(t, err)
	return ts
}

func TestCheckStatuses(t *testing.T) {
	root := newCA(t, "Test Root CA", nil)
	inter := newCA(t, "Test Intermediate CA", root)
	other := newCA(t, "Other Root CA", nil)
	lastMonth := now.AddDate(0, -1, 0)

	tests := []struct {
		name       string
		host       string    // what we check
		issuer     *testCA   // who signs the served cert
		names      []string  // SANs on the served cert
		notBefore  time.Time // validity window of the served cert
		notAfter   time.Time
		roots      *x509.CertPool // what Check trusts
		want       ssl.Status
		daysLeft   int
		chainValid bool
		chainErr   string // substring
	}{
		{
			name: "valid via intermediate", host: "valid.test",
			issuer: inter, names: []string{"valid.test", "www.valid.test"},
			notBefore: lastMonth, notAfter: now.AddDate(0, 0, 90), roots: root.pool(),
			want: ssl.StatusOK, daysLeft: 90, chainValid: true,
		},
		{
			name: "exactly warn-days left is ok", host: "boundary.test",
			issuer: root, names: []string{"boundary.test"},
			notBefore: lastMonth, notAfter: now.AddDate(0, 0, 14), roots: root.pool(),
			want: ssl.StatusOK, daysLeft: 14, chainValid: true,
		},
		{
			name: "expiring in 5 days", host: "soon.test",
			issuer: root, names: []string{"soon.test"},
			notBefore: lastMonth, notAfter: now.Add(5*24*time.Hour + time.Hour), roots: root.pool(),
			want: ssl.StatusExpiring, daysLeft: 5, chainValid: true,
		},
		{
			name: "expired 36 hours ago", host: "old.test",
			issuer: root, names: []string{"old.test"},
			notBefore: now.AddDate(-1, 0, 0), notAfter: now.Add(-36 * time.Hour), roots: root.pool(),
			want: ssl.StatusExpired, daysLeft: -2, chainErr: "expired",
		},
		{
			name: "wrong host name", host: "wrong.test",
			issuer: root, names: []string{"other.test"},
			notBefore: lastMonth, notAfter: now.AddDate(0, 0, 60), roots: root.pool(),
			want: ssl.StatusInvalid, daysLeft: 60, chainErr: "other.test",
		},
		{
			name: "untrusted CA", host: "selfish.test",
			issuer: root, names: []string{"selfish.test"},
			notBefore: lastMonth, notAfter: now.AddDate(0, 0, 60), roots: other.pool(),
			want: ssl.StatusInvalid, daysLeft: 60, chainErr: "unknown authority",
		},
		{
			name: "not yet valid", host: "future.test",
			issuer: root, names: []string{"future.test"},
			notBefore: now.AddDate(0, 0, 1), notAfter: now.AddDate(0, 0, 60), roots: root.pool(),
			want: ssl.StatusInvalid, daysLeft: 60, chainErr: "not yet valid",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			addr := serveTLS(t, tt.issuer.leaf(t, tt.names, tt.notBefore, tt.notAfter))
			d := ssl.Deps{
				Dial:  router(map[string]string{tt.host + ":443": addr}),
				Roots: tt.roots,
				Now:   func() time.Time { return now },
			}
			r := ssl.Check(t.Context(), d, mustTargets(t, tt.host), ssl.Options{WarnDays: 14, Timeout: 5 * time.Second})

			require.Len(t, r.Certificates, 1)
			c := r.Certificates[0]
			assert.Empty(t, c.Error)
			assert.Equal(t, tt.want, c.Status)
			assert.Equal(t, tt.daysLeft, c.DaysLeft)
			assert.Equal(t, tt.chainValid, c.ChainValid)
			if tt.chainErr != "" {
				assert.Contains(t, c.ChainError, tt.chainErr)
			} else {
				assert.Empty(t, c.ChainError)
			}
			assert.Equal(t, tt.host, c.Domain)
			assert.Equal(t, tt.host+":443", c.Address)
			assert.Equal(t, "TLS 1.3", c.TLSVersion)
			assert.NotEmpty(t, c.Serial)
			assert.False(t, c.NotAfter.IsZero())
			assert.Equal(t, 1, r.Counts[tt.want])
			assert.Equal(t, 14, r.WarnDays)
			assert.Equal(t, tt.want != ssl.StatusOK, r.Failed())
		})
	}
}

func TestCheckValidDetails(t *testing.T) {
	root := newCA(t, "Test Root CA", nil)
	inter := newCA(t, "Test Intermediate CA", root)
	addr := serveTLS(t, inter.leaf(t, []string{"valid.test", "www.valid.test", "127.0.0.1"}, now.AddDate(0, -1, 0), now.AddDate(0, 0, 90)))

	d := ssl.Deps{
		Dial:  router(map[string]string{"valid.test:443": addr}),
		Roots: root.pool(),
		Now:   func() time.Time { return now },
	}
	r := ssl.Check(t.Context(), d, mustTargets(t, "https://Valid.test/login"), ssl.Options{WarnDays: -1})
	require.Len(t, r.Certificates, 1)
	c := r.Certificates[0]

	assert.Equal(t, ssl.StatusOK, c.Status)
	assert.Equal(t, "https://Valid.test/login", c.Domain, "Domain keeps the original input")
	assert.Equal(t, "valid.test", c.Subject)
	assert.Equal(t, "Test Intermediate CA", c.Issuer)
	assert.Equal(t, []string{"valid.test", "www.valid.test", "127.0.0.1"}, c.SANs)
	assert.Equal(t, now.AddDate(0, 0, 90), c.NotAfter.UTC())
	assert.Equal(t, ssl.DefaultWarnDays, r.WarnDays, "negative WarnDays falls back to the default")
	assert.False(t, r.Failed())
}

// An IP target: no SNI is sent and verification matches IP SANs.
func TestCheckIPTarget(t *testing.T) {
	root := newCA(t, "Test Root CA", nil)
	addr := serveTLS(t, root.leaf(t, []string{"127.0.0.1"}, now.AddDate(0, -1, 0), now.AddDate(0, 0, 90)))

	d := ssl.Deps{Roots: root.pool(), Now: func() time.Time { return now }}
	r := ssl.Check(t.Context(), d, mustTargets(t, addr), ssl.Options{})
	require.Len(t, r.Certificates, 1)
	assert.Equal(t, ssl.StatusOK, r.Certificates[0].Status, r.Certificates[0].ChainError)
}

func TestCheckConnectionErrors(t *testing.T) {
	d := ssl.Deps{
		Dial: router(map[string]string{
			"down.test:443":   closedAddr(t),
			"silent.test:443": serveSilent(t),
		}),
		Now: func() time.Time { return now },
	}
	r := ssl.Check(t.Context(), d, mustTargets(t, "down.test", "silent.test"), ssl.Options{Timeout: 300 * time.Millisecond})

	require.Len(t, r.Certificates, 2)
	for _, c := range r.Certificates {
		assert.Equal(t, ssl.StatusError, c.Status, c.Domain)
		assert.NotEmpty(t, c.Error, c.Domain)
		assert.False(t, c.ChainValid)
		assert.True(t, c.NotAfter.IsZero())
	}
	assert.Contains(t, r.Certificates[0].Error, "refused")
	assert.Equal(t, 2, r.Counts[ssl.StatusError])
	assert.True(t, r.Failed())
}

func TestCheckOrderAndDedupe(t *testing.T) {
	root := newCA(t, "Test Root CA", nil)
	routes := map[string]string{}
	var hosts []string
	for i, days := range []int{90, 5, 60, 30, 3, 200} {
		h := string(rune('a'+i)) + ".test"
		hosts = append(hosts, h)
		routes[h+":443"] = serveTLS(t, root.leaf(t, []string{h}, now.AddDate(0, -1, 0), now.AddDate(0, 0, days).Add(time.Hour)))
	}

	var dials atomic.Int32
	dial := router(routes)
	d := ssl.Deps{
		Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			dials.Add(1)
			return dial(ctx, network, addr)
		},
		Roots: root.pool(),
		Now:   func() time.Time { return now },
	}
	// "https://a.test/" is the same address as "a.test": checked once, reported twice.
	inputs := append(append([]string{}, hosts...), "https://a.test/")
	r := ssl.Check(t.Context(), d, mustTargets(t, inputs...), ssl.Options{WarnDays: 14, Concurrency: 2})

	require.Len(t, r.Certificates, len(inputs))
	for i, c := range r.Certificates {
		assert.Equal(t, inputs[i], c.Domain)
	}
	assert.Equal(t, []int{90, 5, 60, 30, 3, 200, 90}, func() []int {
		var out []int
		for _, c := range r.Certificates {
			out = append(out, c.DaysLeft)
		}
		return out
	}())
	assert.Equal(t, int32(len(hosts)), dials.Load(), "duplicate address dialled once")
	assert.Equal(t, map[ssl.Status]int{ssl.StatusOK: 5, ssl.StatusExpiring: 2}, r.Counts)
	assert.True(t, r.Failed())
}

func TestCheckCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	d := ssl.Deps{Dial: router(map[string]string{"x.test:443": serveSilent(t)})}
	r := ssl.Check(ctx, d, mustTargets(t, "x.test", "y.test"), ssl.Options{})
	require.Len(t, r.Certificates, 2)
	for _, c := range r.Certificates {
		assert.Equal(t, ssl.StatusError, c.Status)
		assert.Contains(t, c.Error, "canceled")
	}
}

func TestReportFailed(t *testing.T) {
	assert.False(t, ssl.Report{}.Failed(), "nothing checked, nothing failed")
	assert.False(t, ssl.Report{Certificates: []ssl.Cert{{Status: ssl.StatusOK}, {Status: ssl.StatusOK}}}.Failed())
	for _, s := range []ssl.Status{ssl.StatusExpiring, ssl.StatusExpired, ssl.StatusInvalid, ssl.StatusError} {
		r := ssl.Report{Certificates: []ssl.Cert{{Status: ssl.StatusOK}, {Status: s}}}
		assert.True(t, r.Failed(), s)
	}
}

func TestCertJSON(t *testing.T) {
	b, err := json.Marshal(ssl.Cert{Domain: "x.test", Address: "x.test:443", Status: ssl.StatusError, Error: "boom"})
	require.NoError(t, err)
	s := string(b)
	assert.Contains(t, s, `"days_left":0`)
	assert.Contains(t, s, `"chain_valid":false`)
	assert.NotContains(t, s, "not_after", "zero times are omitted")
	assert.NotContains(t, s, "sans")
}

// WarnDays 0 disables the "expiring" status: only expired certs fail.
func TestCheckWarnDaysZero(t *testing.T) {
	root := newCA(t, "Test Root CA", nil)
	addr := serveTLS(t, root.leaf(t, []string{"soon.test"}, now.AddDate(0, -1, 0), now.Add(2*time.Hour)))
	d := ssl.Deps{
		Dial:  router(map[string]string{"soon.test:443": addr}),
		Roots: root.pool(),
		Now:   func() time.Time { return now },
	}
	r := ssl.Check(t.Context(), d, mustTargets(t, "soon.test"), ssl.Options{WarnDays: 0})
	require.Len(t, r.Certificates, 1)
	assert.Equal(t, 0, r.Certificates[0].DaysLeft)
	assert.Equal(t, ssl.StatusOK, r.Certificates[0].Status)
	assert.Equal(t, 0, r.WarnDays)
	assert.False(t, r.Failed())
}
