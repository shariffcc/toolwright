package dnscheck

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// udpSize is the EDNS0 buffer size tw advertises: the value DNS Flag Day
// 2020 recommends, small enough to avoid IP fragmentation. Larger answers
// come back truncated and are asked again over TCP.
const udpSize = 1232

// reply is one resolver's answer to one question.
type reply struct {
	rcode  dnsmessage.RCode
	values []string
	ttl    uint32 // lowest TTL of the records; 0 when there are none
	tcp    bool   // came over TCP after a truncated UDP answer
}

// dialFunc opens a connection; tests and Deps can replace net.Dialer.
type dialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// exchange asks server one question: over UDP first, and over TCP again
// when the UDP answer is truncated. ctx carries the per-query timeout.
func exchange(ctx context.Context, dial dialFunc, server string, name dnsmessage.Name, qtype dnsmessage.Type) (reply, error) {
	id := uint16(rand.Uint32()) //nolint:gosec // a query ID, not a secret
	q := dnsmessage.Question{Name: name, Type: qtype, Class: dnsmessage.ClassINET}
	packet, err := buildQuery(id, q)
	if err != nil {
		return reply{}, err
	}
	msg, err := exchangeUDP(ctx, dial, server, id, q, packet)
	if err != nil {
		return reply{}, err
	}
	tcp := false
	if msg.Truncated {
		if msg, err = exchangeTCP(ctx, dial, server, id, q, packet); err != nil {
			return reply{}, fmt.Errorf("truncated over UDP, then TCP: %w", err)
		}
		tcp = true
	}
	r := reply{rcode: msg.RCode, tcp: tcp}
	r.values, r.ttl = answerValues(msg, qtype)
	return r, nil
}

// buildQuery packs a recursive query with an EDNS0 OPT record.
func buildQuery(id uint16, q dnsmessage.Question) ([]byte, error) {
	// RecursionDesired: ask the resolver to find the answer for us.
	// Without it public resolvers answer REFUSED or with a referral.
	b := dnsmessage.NewBuilder(make([]byte, 0, 512), dnsmessage.Header{ID: id, RecursionDesired: true})
	b.EnableCompression()
	if err := b.StartQuestions(); err != nil {
		return nil, err
	}
	if err := b.Question(q); err != nil {
		return nil, err
	}
	if err := b.StartAdditionals(); err != nil {
		return nil, err
	}
	var opt dnsmessage.ResourceHeader
	if err := opt.SetEDNS0(udpSize, dnsmessage.RCodeSuccess, false); err != nil {
		return nil, err
	}
	if err := b.OPTResource(opt, dnsmessage.OPTResource{}); err != nil {
		return nil, err
	}
	return b.Finish()
}

// deadline applies ctx's deadline to a connection: reads and writes on a
// net.Conn do not watch ctx themselves.
func deadline(ctx context.Context, c net.Conn) {
	if d, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(d)
	}
}

func exchangeUDP(ctx context.Context, dial dialFunc, server string, id uint16, q dnsmessage.Question, packet []byte) (dnsmessage.Message, error) {
	conn, err := dial(ctx, "udp", server)
	if err != nil {
		return dnsmessage.Message{}, err
	}
	defer conn.Close()
	deadline(ctx, conn)
	if _, err := conn.Write(packet); err != nil {
		return dnsmessage.Message{}, err
	}
	buf := make([]byte, 65535)
	for {
		n, err := conn.Read(buf)
		if err != nil {
			return dnsmessage.Message{}, err
		}
		msg, ok := matching(buf[:n], id, q)
		if ok {
			return msg, nil
		}
		// A stray or spoofed packet: keep waiting for ours until the deadline.
	}
}

func exchangeTCP(ctx context.Context, dial dialFunc, server string, id uint16, q dnsmessage.Question, packet []byte) (dnsmessage.Message, error) {
	conn, err := dial(ctx, "tcp", server)
	if err != nil {
		return dnsmessage.Message{}, err
	}
	defer conn.Close()
	deadline(ctx, conn)
	// Over TCP every message is preceded by its length in two bytes.
	framed := binary.BigEndian.AppendUint16(make([]byte, 0, len(packet)+2), uint16(len(packet))) //nolint:gosec // a query is far below 64 KiB
	if _, err := conn.Write(append(framed, packet...)); err != nil {
		return dnsmessage.Message{}, err
	}
	var size [2]byte
	if _, err := io.ReadFull(conn, size[:]); err != nil {
		return dnsmessage.Message{}, err
	}
	body := make([]byte, binary.BigEndian.Uint16(size[:]))
	if _, err := io.ReadFull(conn, body); err != nil {
		return dnsmessage.Message{}, err
	}
	msg, ok := matching(body, id, q)
	if !ok {
		return dnsmessage.Message{}, errors.New("the TCP answer does not match the question")
	}
	return msg, nil
}

// matching parses a packet and accepts it only as the answer to our
// query: a response, with our ID and our question.
func matching(packet []byte, id uint16, q dnsmessage.Question) (dnsmessage.Message, bool) {
	var msg dnsmessage.Message
	if err := msg.Unpack(packet); err != nil {
		return msg, false
	}
	if !msg.Response || msg.ID != id {
		return msg, false
	}
	if len(msg.Questions) != 1 || msg.Questions[0].Type != q.Type ||
		!strings.EqualFold(msg.Questions[0].Name.String(), q.Name.String()) {
		return msg, false
	}
	return msg, true
}

// answerValues returns the answer records of the asked type as sorted,
// unique strings, and their lowest TTL. For an A query that hits a CNAME,
// the CNAME record is skipped here: the CNAME row shows the chain.
func answerValues(msg dnsmessage.Message, qtype dnsmessage.Type) ([]string, uint32) {
	values := []string{}
	var ttl uint32
	for _, rr := range msg.Answers {
		if rr.Header.Type != qtype {
			continue
		}
		v := formatRecord(rr.Body)
		if v == "" {
			continue
		}
		if len(values) == 0 || rr.Header.TTL < ttl {
			ttl = rr.Header.TTL
		}
		values = append(values, v)
	}
	slices.Sort(values)
	return slices.Compact(values), ttl
}

// formatRecord renders one record's data. Names are lower-cased (DNS
// names are case-insensitive) and keep their trailing dot; TXT strings
// are case-sensitive and are joined, as SPF and DKIM readers do.
func formatRecord(body dnsmessage.ResourceBody) string {
	switch b := body.(type) {
	case *dnsmessage.AResource:
		return netip.AddrFrom4(b.A).String()
	case *dnsmessage.AAAAResource:
		return netip.AddrFrom16(b.AAAA).String()
	case *dnsmessage.CNAMEResource:
		return strings.ToLower(b.CNAME.String())
	case *dnsmessage.NSResource:
		return strings.ToLower(b.NS.String())
	case *dnsmessage.MXResource:
		return strconv.Itoa(int(b.Pref)) + " " + strings.ToLower(b.MX.String())
	case *dnsmessage.TXTResource:
		return strings.Join(b.TXT, "")
	}
	return ""
}

// rcodeName is the status for an rcode: NOERROR, NXDOMAIN, SERVFAIL,
// REFUSED, ... as dig prints them.
func rcodeName(c dnsmessage.RCode) string {
	switch c {
	case dnsmessage.RCodeSuccess:
		return StatusNoError
	case dnsmessage.RCodeNameError:
		return StatusNXDomain
	case dnsmessage.RCodeServerFailure:
		return StatusServFail
	case dnsmessage.RCodeRefused:
		return "REFUSED"
	case dnsmessage.RCodeFormatError:
		return "FORMERR"
	case dnsmessage.RCodeNotImplemented:
		return "NOTIMP"
	}
	return "RCODE" + strconv.Itoa(int(c))
}

// isTimeout reports whether err is a deadline (the per-query timeout).
func isTimeout(err error) bool {
	var ne net.Error
	return errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout())
}

// ms is a duration in milliseconds with one decimal.
func ms(d time.Duration) float64 { return float64(d.Microseconds()/100) / 10 }
