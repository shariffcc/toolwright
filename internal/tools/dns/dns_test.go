package dnscheck

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/dns/dnsmessage"

	"github.com/shariffcc/toolwright/internal/platform"
)

// zone is what a test server knows: answers per record type.
type zone struct {
	rcode    dnsmessage.RCode
	records  map[dnsmessage.Type][]dnsmessage.Resource
	truncate bool // answer UDP queries with TC set and no records
	drop     bool // never answer (timeout)
}

// testServer is a DNS server on 127.0.0.1, UDP and TCP on the same random
// port (the client retries truncated answers on the same address).
type testServer struct {
	addr     string
	tcpCount atomic.Int32
}

func startServer(t *testing.T, z zone) *testServer {
	t.Helper()
	var udp net.PacketConn
	var tcp net.Listener
	// Bind UDP on a random port, then TCP on the same one; retry when that
	// TCP port happens to be taken.
	for range 20 {
		u, err := (&net.ListenConfig{}).ListenPacket(context.Background(), "udp", "127.0.0.1:0")
		require.NoError(t, err)
		l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", u.LocalAddr().String())
		if err == nil {
			udp, tcp = u, l
			break
		}
		_ = u.Close()
	}
	require.NotNil(t, udp, "could not bind UDP and TCP on the same port")
	t.Cleanup(func() { _ = udp.Close(); _ = tcp.Close() })
	s := &testServer{addr: udp.LocalAddr().String()}

	go func() {
		buf := make([]byte, 65535)
		for {
			n, from, err := udp.ReadFrom(buf)
			if err != nil {
				return
			}
			if z.drop {
				continue
			}
			if resp := answer(t, buf[:n], z, z.truncate); resp != nil {
				_, _ = udp.WriteTo(resp, from)
			}
		}
	}()
	go func() {
		for {
			c, err := tcp.Accept()
			if err != nil {
				return
			}
			s.tcpCount.Add(1)
			go func() {
				defer c.Close()
				var size [2]byte
				if _, err := io.ReadFull(c, size[:]); err != nil {
					return
				}
				q := make([]byte, binary.BigEndian.Uint16(size[:]))
				if _, err := io.ReadFull(c, q); err != nil {
					return
				}
				resp := answer(t, q, z, false)
				out := binary.BigEndian.AppendUint16(nil, uint16(len(resp)))
				_, _ = c.Write(append(out, resp...))
			}()
		}
	}()
	return s
}

// answer builds the response to one query packet.
func answer(t *testing.T, packet []byte, z zone, truncate bool) []byte {
	var p dnsmessage.Parser
	h, err := p.Start(packet)
	if err != nil {
		return nil
	}
	q, err := p.Question()
	if err != nil {
		return nil
	}
	assert.True(t, h.RecursionDesired, "queries must ask for recursion")
	assert.True(t, q.Name.String()[len(q.Name.String())-1] == '.', "always an FQDN")
	msg := dnsmessage.Message{
		Header:    dnsmessage.Header{ID: h.ID, Response: true, RecursionAvailable: true, RCode: z.rcode, Truncated: truncate},
		Questions: []dnsmessage.Question{q},
	}
	if !truncate {
		for _, rr := range z.records[q.Type] {
			rr.Header.Name = q.Name
			rr.Header.Class = dnsmessage.ClassINET
			msg.Answers = append(msg.Answers, rr)
		}
	}
	out, err := msg.Pack()
	assert.NoError(t, err) // assert, not require: this runs on the server goroutine
	return out
}

func a(ip string, ttl uint32) dnsmessage.Resource {
	addr := net.ParseIP(ip).To4()
	return dnsmessage.Resource{Header: dnsmessage.ResourceHeader{Type: dnsmessage.TypeA, TTL: ttl}, Body: &dnsmessage.AResource{A: [4]byte(addr)}}
}

func mx(pref uint16, host string) dnsmessage.Resource {
	return dnsmessage.Resource{
		Header: dnsmessage.ResourceHeader{Type: dnsmessage.TypeMX, TTL: 300},
		Body:   &dnsmessage.MXResource{Pref: pref, MX: dnsmessage.MustNewName(host)},
	}
}

func txt(parts ...string) dnsmessage.Resource {
	return dnsmessage.Resource{Header: dnsmessage.ResourceHeader{Type: dnsmessage.TypeTXT, TTL: 60}, Body: &dnsmessage.TXTResource{TXT: parts}}
}

func cname(target string) dnsmessage.Resource {
	return dnsmessage.Resource{Header: dnsmessage.ResourceHeader{Type: dnsmessage.TypeCNAME, TTL: 60}, Body: &dnsmessage.CNAMEResource{CNAME: dnsmessage.MustNewName(target)}}
}

func res(name string, s *testServer) Resolver { return Resolver{Name: name, Address: s.addr} }

func check(t *testing.T, opts Options, resolvers ...Resolver) (Report, []string) {
	t.Helper()
	if opts.Timeout == 0 {
		opts.Timeout = 300 * time.Millisecond
	}
	rep, warnings, err := Check(context.Background(), Deps{}, "example.com.", resolvers, opts)
	require.NoError(t, err)
	return rep, warnings
}

func TestAgreement(t *testing.T) {
	z := zone{records: map[dnsmessage.Type][]dnsmessage.Resource{
		dnsmessage.TypeA:  {a("192.0.2.2", 300), a("192.0.2.1", 120), a("192.0.2.1", 120)},
		dnsmessage.TypeMX: {mx(20, "Mail2.Example.com."), mx(10, "mail.example.com.")},
	}}
	one, two := startServer(t, z), startServer(t, z)
	rep, warnings := check(t, Options{Types: []Type{TypeA, TypeMX, TypeAAAA}}, res("one", one), res("two", two))
	assert.Empty(t, warnings)
	assert.True(t, rep.Reachable)
	assert.Zero(t, rep.Conflicts)

	A := rep.Results[0]
	assert.True(t, A.Agree)
	assert.Equal(t, 2, A.Answered)
	require.Len(t, A.Groups, 1)
	assert.Equal(t, []string{"192.0.2.1", "192.0.2.2"}, A.Groups[0].Values, "sorted and de-duplicated")
	assert.Equal(t, []string{"one", "two"}, A.Groups[0].Resolvers)
	assert.Equal(t, uint32(120), *A.Answers[0].TTL, "lowest TTL")
	assert.Equal(t, StatusNoError, A.Answers[0].Status)

	assert.Equal(t, []string{"10 mail.example.com.", "20 mail2.example.com."}, rep.Results[1].Groups[0].Values, "names lower-cased")

	AAAA := rep.Results[2]
	assert.True(t, AAAA.Agree, "no records anywhere is agreement")
	assert.Empty(t, AAAA.Groups[0].Values)
	assert.Nil(t, AAAA.Answers[0].TTL)
}

func TestTruncationFallsBackToTCP(t *testing.T) {
	z := zone{truncate: true, records: map[dnsmessage.Type][]dnsmessage.Resource{
		dnsmessage.TypeTXT: {txt("v=spf1 ", "-all"), txt("second")},
	}}
	s := startServer(t, z)
	rep, warnings := check(t, Options{Types: []Type{TypeTXT}}, res("big", s))
	assert.Empty(t, warnings)
	ans := rep.Results[0].Answers[0]
	assert.True(t, ans.TCP)
	assert.Equal(t, StatusNoError, ans.Status)
	assert.Equal(t, []string{"second", "v=spf1 -all"}, ans.Values, "TXT strings are joined")
	assert.Equal(t, int32(1), s.tcpCount.Load())
}

func TestNXDomainVersusRecordsIsAConflict(t *testing.T) {
	good := startServer(t, zone{records: map[dnsmessage.Type][]dnsmessage.Resource{dnsmessage.TypeA: {a("192.0.2.1", 60)}}})
	nx := startServer(t, zone{rcode: dnsmessage.RCodeNameError})
	rep, _ := check(t, Options{Types: []Type{TypeA}}, res("good", good), res("nx", nx))
	A := rep.Results[0]
	assert.Equal(t, StatusNXDomain, A.Answers[1].Status)
	assert.Equal(t, 2, A.Answered, "NXDOMAIN is an answer")
	assert.True(t, A.Conflict, "existence differs, even for A without --strict")
	assert.Equal(t, 1, rep.Conflicts)
}

func TestAddressDifferencesNeedStrict(t *testing.T) {
	one := startServer(t, zone{records: map[dnsmessage.Type][]dnsmessage.Resource{dnsmessage.TypeA: {a("192.0.2.1", 60)}}})
	two := startServer(t, zone{records: map[dnsmessage.Type][]dnsmessage.Resource{dnsmessage.TypeA: {a("192.0.2.2", 60)}}})

	rep, warnings := check(t, Options{Types: []Type{TypeA}}, res("one", one), res("two", two))
	assert.False(t, rep.Results[0].Agree)
	assert.False(t, rep.Results[0].Conflict)
	assert.Zero(t, rep.Conflicts)
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "CDN")

	rep, _ = check(t, Options{Types: []Type{TypeA}, Strict: true}, res("one", one), res("two", two))
	assert.True(t, rep.Results[0].Conflict)
}

func TestCNAMEDifferenceIsAConflict(t *testing.T) {
	one := startServer(t, zone{records: map[dnsmessage.Type][]dnsmessage.Resource{dnsmessage.TypeCNAME: {cname("a.cdn.example.")}}})
	two := startServer(t, zone{records: map[dnsmessage.Type][]dnsmessage.Resource{dnsmessage.TypeCNAME: {cname("b.cdn.example.")}}})
	rep, _ := check(t, Options{Types: []Type{TypeCNAME}}, res("one", one), res("two", two))
	assert.True(t, rep.Results[0].Conflict)
}

func TestFailedResolversAreWarnings(t *testing.T) {
	good := startServer(t, zone{records: map[dnsmessage.Type][]dnsmessage.Resource{dnsmessage.TypeA: {a("192.0.2.1", 60)}}})
	servfail := startServer(t, zone{rcode: dnsmessage.RCodeServerFailure})
	silent := startServer(t, zone{drop: true})
	rep, warnings := check(t, Options{Types: []Type{TypeA, TypeMX}}, res("good", good), res("broken", servfail), res("silent", silent))

	A := rep.Results[0]
	assert.Equal(t, StatusServFail, A.Answers[1].Status)
	assert.Equal(t, StatusTimeout, A.Answers[2].Status)
	assert.Equal(t, 1, A.Answered)
	assert.Equal(t, 2, A.Failed)
	assert.True(t, A.Agree)
	assert.Zero(t, rep.Conflicts)
	assert.True(t, rep.Reachable)
	assert.Contains(t, warnings, "resolver broken ("+servfail.addr+"): SERVFAIL (every query)")
	assert.Contains(t, warnings, "resolver silent ("+silent.addr+"): timeout (every query)")
}

func TestNothingAnswersIsUnreachable(t *testing.T) {
	unreachable := func(context.Context, string, string) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: "udp", Err: os.NewSyscallError("connect", syscall.ENETUNREACH)}
	}
	rep, warnings, err := Check(context.Background(), Deps{Dial: unreachable}, "example.com.",
		[]Resolver{{Name: "x", Address: "192.0.2.1:53"}}, Options{Types: []Type{TypeA}})
	require.NoError(t, err)
	assert.False(t, rep.Reachable)
	assert.Equal(t, StatusError, rep.Results[0].Answers[0].Status)
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "network is unreachable")
}

func TestNormalizeDomain(t *testing.T) {
	for in, want := range map[string]string{
		"Example.COM": "example.com.", "example.com.": "example.com.", "_dmarc.example.com": "_dmarc.example.com.",
	} {
		got, err := NormalizeDomain(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got)
	}
	for _, bad := range []string{"", ".", "https://example.com", "a..b", "exa mple.com", "bücher.de", "user@example.com", "-a.example.com", "a-.example.com"} {
		_, err := NormalizeDomain(bad)
		assert.Error(t, err, bad)
	}
}

func TestParseResolverAndType(t *testing.T) {
	r, err := ParseResolver("1.1.1.1")
	require.NoError(t, err)
	assert.Equal(t, "1.1.1.1:53", r.Address)
	r, err = ParseResolver("[2606:4700::1111]:5353")
	require.NoError(t, err)
	assert.Equal(t, "[2606:4700::1111]:5353", r.Address)
	_, err = ParseResolver("dns.google")
	assert.Error(t, err)

	ty, err := ParseType("mx")
	require.NoError(t, err)
	assert.Equal(t, TypeMX, ty)
	_, err = ParseType("SRV")
	assert.Error(t, err)
}

func TestSystemResolvers(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "etc"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "etc", "resolv.conf"), []byte("nameserver 127.0.0.53\nnameserver ::1\n"), 0o644))
	rs, err := SystemResolvers(platform.OSFS{Root: root})
	require.NoError(t, err)
	require.Len(t, rs, 2)
	assert.Equal(t, "127.0.0.53:53", rs[0].Address)
	assert.Equal(t, "system 127.0.0.53", rs[0].Label())
	assert.Equal(t, "[::1]:53", rs[1].Address)
}

func TestEverySERVFAILIsStillReachable(t *testing.T) {
	// A domain with broken DNSSEC: every resolver replies SERVFAIL. The
	// network works, so this is failed resolvers (warnings), not "offline".
	one := startServer(t, zone{rcode: dnsmessage.RCodeServerFailure})
	two := startServer(t, zone{rcode: dnsmessage.RCodeServerFailure})
	rep, warnings := check(t, Options{Types: []Type{TypeA}}, res("one", one), res("two", two))
	assert.True(t, rep.Reachable)
	assert.Zero(t, rep.Results[0].Answered)
	assert.Zero(t, rep.Conflicts)
	assert.Len(t, warnings, 2)
}
