package cli

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/dns/dnsmessage"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/testutil"
	dnscheck "github.com/shariffcc/toolwright/internal/tools/dns"
)

func dnsU32(v uint32) *uint32 { return &v }

func dnsSampleReport() dnscheck.Report {
	return dnscheck.Report{
		Domain: "example.com.",
		Resolvers: []dnscheck.Resolver{
			{Name: "cloudflare", Address: "1.1.1.1:53"},
			{Name: "google", Address: "8.8.8.8:53"},
			{Name: "system", Address: "127.0.0.53:53", System: true},
		},
		Results: []dnscheck.Result{
			{
				Type: dnscheck.TypeA, Answered: 3, Agree: true,
				Answers: []dnscheck.Answer{
					{Resolver: "cloudflare", Status: "NOERROR", Values: []string{"192.0.2.1"}, TTL: dnsU32(300), Ms: 11.2},
					{Resolver: "google", Status: "NOERROR", Values: []string{"192.0.2.1"}, TTL: dnsU32(120), Ms: 14.9},
					{Resolver: "system 127.0.0.53", Status: "NOERROR", Values: []string{"192.0.2.1"}, TTL: dnsU32(300), Ms: 0.8},
				},
				Groups: []dnscheck.Group{{Values: []string{"192.0.2.1"}, Resolvers: []string{"cloudflare", "google", "system 127.0.0.53"}, TTLMin: dnsU32(120), TTLMax: dnsU32(300)}},
			},
			{
				Type: dnscheck.TypeMX, Answered: 2, Failed: 1, Conflict: true,
				Answers: []dnscheck.Answer{
					{Resolver: "cloudflare", Status: "NOERROR", Values: []string{"10 mx1.example.com.", "20 mx2.example.com."}, TTL: dnsU32(3600), Ms: 10.1},
					{Resolver: "google", Status: "NOERROR", Values: []string{"10 old-mx.example.com."}, TTL: dnsU32(60), Ms: 15},
					{Resolver: "system 127.0.0.53", Status: "timeout", Values: []string{}, Error: "no answer within 2s", Ms: 2000},
				},
				Groups: []dnscheck.Group{
					{Values: []string{"10 mx1.example.com.", "20 mx2.example.com."}, Resolvers: []string{"cloudflare"}, TTLMin: dnsU32(3600), TTLMax: dnsU32(3600)},
					{Values: []string{"10 old-mx.example.com."}, Resolvers: []string{"google"}, TTLMin: dnsU32(60), TTLMax: dnsU32(60)},
				},
			},
			{
				Type: dnscheck.TypeAAAA, Answered: 3, Agree: true,
				Answers: []dnscheck.Answer{
					{Resolver: "cloudflare", Status: "NOERROR", Values: []string{}, Ms: 9},
					{Resolver: "google", Status: "NOERROR", Values: []string{}, Ms: 9},
					{Resolver: "system 127.0.0.53", Status: "NOERROR", Values: []string{}, Ms: 1},
				},
				Groups: []dnscheck.Group{{Values: []string{}, Resolvers: []string{"cloudflare", "google", "system 127.0.0.53"}}},
			},
		},
		Conflicts: 1, Reachable: true,
	}
}

func TestRenderDNSGolden(t *testing.T) {
	r, buf := plainRenderer()
	renderDNS(r, dnsSampleReport())
	testutil.Golden(t, "dns_plain", buf.Bytes())
	netJSONGolden(t, "dns_json", dnsSampleReport())
}

// dnsTestServer answers every query from a fixed table on 127.0.0.1 (UDP
// only: the truncation fallback is tested in the dnscheck package).
func dnsTestServer(t *testing.T, mx string) string {
	t.Helper()
	conn, err := (&net.ListenConfig{}).ListenPacket(context.Background(), "udp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	go func() {
		buf := make([]byte, 65535)
		for {
			n, from, err := conn.ReadFrom(buf)
			if err != nil {
				return
			}
			var q dnsmessage.Message
			if q.Unpack(buf[:n]) != nil || len(q.Questions) != 1 {
				continue
			}
			resp := dnsmessage.Message{
				Header:    dnsmessage.Header{ID: q.ID, Response: true, RecursionAvailable: true},
				Questions: q.Questions,
			}
			hdr := dnsmessage.ResourceHeader{Name: q.Questions[0].Name, Class: dnsmessage.ClassINET, TTL: 300}
			switch q.Questions[0].Type {
			case dnsmessage.TypeA:
				resp.Answers = append(resp.Answers, dnsmessage.Resource{Header: hdr, Body: &dnsmessage.AResource{A: [4]byte{192, 0, 2, 1}}})
			case dnsmessage.TypeMX:
				resp.Answers = append(resp.Answers, dnsmessage.Resource{Header: hdr, Body: &dnsmessage.MXResource{Pref: 10, MX: dnsmessage.MustNewName(mx)}})
			}
			if out, err := resp.Pack(); err == nil {
				_, _ = conn.WriteTo(out, from)
			}
		}
	}()
	return conn.LocalAddr().String()
}

type dnsEnvelope struct {
	OK    bool            `json:"ok"`
	Data  dnscheck.Report `json:"data"`
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Warnings []string `json:"warnings"`
}

func dnsRun(t *testing.T, args ...string) (int, dnsEnvelope) {
	t.Helper()
	code, out, _ := run(t, append([]string{"dns", "--json"}, args...)...)
	var env dnsEnvelope
	require.NoError(t, json.Unmarshal([]byte(out), &env), out)
	return code, env
}

func TestDNSAgreeingResolvers(t *testing.T) {
	isolate(t)
	one, two := dnsTestServer(t, "mail.example.com."), dnsTestServer(t, "mail.example.com.")
	code, env := dnsRun(t, "Example.com", "--resolver", one, "--resolver", two, "--type", "a,mx")
	assert.Equal(t, apperr.ExitOK, code)
	assert.True(t, env.OK)
	assert.Equal(t, "example.com.", env.Data.Domain)
	require.Len(t, env.Data.Results, 2)
	assert.Equal(t, []string{"10 mail.example.com."}, env.Data.Results[1].Groups[0].Values)
	assert.Len(t, env.Data.Resolvers, 2, "--resolver replaces the list, system resolver included")
}

func TestDNSDisagreementExits3(t *testing.T) {
	isolate(t)
	one, two := dnsTestServer(t, "mail.example.com."), dnsTestServer(t, "other.example.net.")
	code, env := dnsRun(t, "example.com", "--resolver", one, "--resolver", two, "--type", "mx")
	assert.Equal(t, apperr.ExitCheckFailed, code)
	assert.Equal(t, string(apperr.CodeCheckFailed), env.Error.Code)
	assert.Contains(t, env.Error.Message, "MX")
	assert.Equal(t, 1, env.Data.Conflicts)
}

func TestDNSNoResolverAnswersIsNetworkUnavailable(t *testing.T) {
	isolate(t)
	// A closed UDP port: the kernel answers "connection refused" at once.
	conn, err := (&net.ListenConfig{}).ListenPacket(context.Background(), "udp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := conn.LocalAddr().String()
	require.NoError(t, conn.Close())

	code, env := dnsRun(t, "example.com", "--resolver", addr, "--type", "a", "--timeout", "300ms")
	assert.Equal(t, apperr.ExitError, code)
	assert.Equal(t, string(apperr.CodeNetworkUnavailable), env.Error.Code)
	assert.False(t, env.Data.Reachable)
	assert.NotEmpty(t, env.Warnings)
}

func TestDNSUsageErrors(t *testing.T) {
	isolate(t)
	for _, args := range [][]string{
		{"dns"},
		{"dns", "https://example.com/"},
		{"dns", "example.com", "--type", "srv"},
		{"dns", "example.com", "--resolver", "dns.google"},
	} {
		code, _, _ := run(t, args...)
		assert.Equal(t, apperr.ExitUsage, code, args)
	}
}

func TestDNSResolversDefaultListPlusSystem(t *testing.T) {
	isolate(t)
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "etc"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "etc", "resolv.conf"), []byte("nameserver 127.0.0.53\n"), 0o644))
	a := setupApp(t)
	a.fs = platform.OSFS{Root: root}

	rs, warnings, err := a.dnsResolvers(nil, nil)
	require.NoError(t, err)
	assert.Empty(t, warnings)
	require.Len(t, rs, len(dnscheck.DefaultResolvers)+1)
	assert.True(t, rs[len(rs)-1].System)
	assert.Equal(t, "127.0.0.53:53", rs[len(rs)-1].Address)

	a.fs = platform.OSFS{Root: t.TempDir()} // no resolv.conf
	_, warnings, err = a.dnsResolvers(nil, nil)
	require.NoError(t, err)
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "system resolver skipped")
}
