// Package dnscheck asks several DNS resolvers the same questions and
// compares their answers: does everyone agree that a record exists, and
// on what it says? It speaks DNS itself (golang.org/x/net/dns/dnsmessage)
// so it can see the rcode (NXDOMAIN vs SERVFAIL vs timeout) and TTLs, and
// it never reads /etc/hosts or applies search domains.
package dnscheck

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/shariffcc/toolwright/internal/platform"
)

// DefaultTimeout bounds each query (UDP plus a TCP retry).
const DefaultTimeout = 2 * time.Second

// Statuses of one answer. The first three are DNS rcodes; "timeout" and
// "error" mean no usable answer arrived.
const (
	StatusNoError  = "NOERROR"
	StatusNXDomain = "NXDOMAIN"
	StatusServFail = "SERVFAIL"
	StatusTimeout  = "timeout"
	StatusError    = "error"
)

// Type is a record type tw compares.
type Type string

// Record types, in the order tw shows them.
const (
	TypeA     Type = "A"
	TypeAAAA  Type = "AAAA"
	TypeCNAME Type = "CNAME"
	TypeMX    Type = "MX"
	TypeTXT   Type = "TXT"
	TypeNS    Type = "NS"
)

// AllTypes is the default set, in display order.
var AllTypes = []Type{TypeA, TypeAAAA, TypeCNAME, TypeMX, TypeTXT, TypeNS}

var wireTypes = map[Type]dnsmessage.Type{
	TypeA: dnsmessage.TypeA, TypeAAAA: dnsmessage.TypeAAAA, TypeCNAME: dnsmessage.TypeCNAME,
	TypeMX: dnsmessage.TypeMX, TypeTXT: dnsmessage.TypeTXT, TypeNS: dnsmessage.TypeNS,
}

// ParseType accepts a record type in any case.
func ParseType(s string) (Type, error) {
	t := Type(strings.ToUpper(strings.TrimSpace(s)))
	if _, ok := wireTypes[t]; !ok {
		return "", fmt.Errorf("unknown record type %q (use A, AAAA, CNAME, MX, TXT or NS)", s)
	}
	return t, nil
}

// strictOnly are the types whose differing values fail the check only
// with Strict: CDNs and geo-DNS hand out different addresses on purpose.
func strictOnly(t Type) bool { return t == TypeA || t == TypeAAAA }

// Resolver is one DNS server to ask.
type Resolver struct {
	Name    string `json:"name"`             // "cloudflare", "system", or the address as configured
	Address string `json:"address"`          // ip:port
	System  bool   `json:"system,omitempty"` // a nameserver from /etc/resolv.conf
}

// Label is how a resolver is shown: its name, or "system 127.0.0.53"
// for a resolv.conf nameserver.
func (r Resolver) Label() string {
	if r.System {
		host, _, _ := net.SplitHostPort(r.Address)
		return r.Name + " " + host
	}
	return r.Name
}

// DefaultResolvers are the public resolvers compared when [dns] resolvers
// is empty. Where a provider runs a filtering and an unfiltered service,
// the unfiltered one is used, so a blocklist does not look like a
// disagreement about the domain's records.
var DefaultResolvers = []Resolver{
	{Name: "cloudflare", Address: "1.1.1.1:53"},
	{Name: "google", Address: "8.8.8.8:53"},
	{Name: "quad9", Address: "9.9.9.10:53"},
	{Name: "opendns", Address: "208.67.222.222:53"},
	{Name: "adguard", Address: "94.140.14.140:53"},
	{Name: "controld", Address: "76.76.2.0:53"},
	{Name: "ultradns", Address: "64.6.64.6:53"},
	{Name: "dns.sb", Address: "185.222.222.222:53"},
}

// ParseResolver accepts "1.1.1.1", "2606:4700::1111", "1.1.1.1:5353" or
// "[2606:4700::1111]:53"; the port defaults to 53. The name is the text
// as given.
func ParseResolver(s string) (Resolver, error) {
	s = strings.TrimSpace(s)
	if ip, err := netip.ParseAddr(s); err == nil {
		return Resolver{Name: s, Address: netip.AddrPortFrom(ip, 53).String()}, nil
	}
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return Resolver{Name: s, Address: ap.String()}, nil
	}
	return Resolver{}, fmt.Errorf("%q is not an IP address or IP:port", s)
}

// SystemResolvers are the nameservers in /etc/resolv.conf, asked the same
// way as the others (behind systemd-resolved that is its 127.0.0.53 stub).
func SystemResolvers(fsys platform.FS) ([]Resolver, error) {
	b, err := fsys.ReadFile("/etc/resolv.conf")
	if err != nil {
		return nil, err
	}
	var out []Resolver
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || f[0] != "nameserver" {
			continue
		}
		ip, err := netip.ParseAddr(f[1])
		if err != nil {
			continue
		}
		out = append(out, Resolver{Name: "system", Address: netip.AddrPortFrom(ip, 53).String(), System: true})
	}
	return out, nil
}

// NormalizeDomain checks a domain name and returns it lower-cased as an
// FQDN with a trailing dot, so resolvers never apply search domains.
func NormalizeDomain(s string) (string, error) {
	d := strings.ToLower(strings.TrimSpace(s))
	if strings.Contains(d, "://") || strings.ContainsAny(d, "/ @") {
		return "", fmt.Errorf("%q is not a domain name (give only the host, e.g. example.com)", s)
	}
	d = strings.TrimSuffix(d, ".")
	if d == "" {
		return "", errors.New("the domain is empty")
	}
	if len(d) > 253 {
		return "", fmt.Errorf("%q is longer than 253 characters", s)
	}
	for _, label := range strings.Split(d, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", fmt.Errorf("%q is not a valid domain name", s)
		}
		for _, c := range label {
			// Letters, digits, '-' and '_' (used by SRV, DKIM and DMARC
			// names). Other text must be given in punycode (xn--...).
			if !validLabelByte(c) {
				return "", fmt.Errorf("%q is not a valid domain name (internationalized names must be given in punycode, xn--...)", s)
			}
		}
	}
	return d + ".", nil
}

// Answer is one resolver's answer for one record type.
type Answer struct {
	Resolver string   `json:"resolver"` // Resolver.Label()
	Status   string   `json:"status"`   // NOERROR, NXDOMAIN, SERVFAIL, REFUSED, timeout, error
	Values   []string `json:"values"`   // sorted; empty when there are no records
	TTL      *uint32  `json:"ttl"`      // lowest TTL of the records; null without records
	TCP      bool     `json:"tcp,omitempty"`
	Error    string   `json:"error,omitempty"`
	Ms       float64  `json:"ms"`
}

// answered reports whether the resolver gave a definite answer. SERVFAIL,
// REFUSED and timeouts are resolver failures, not facts about the domain.
func (a Answer) answered() bool { return a.Status == StatusNoError || a.Status == StatusNXDomain }

// Group is a set of resolvers that gave the same answer.
type Group struct {
	Values    []string `json:"values"` // empty: "no such record" (NXDOMAIN or an empty NOERROR)
	Resolvers []string `json:"resolvers"`
	TTLMin    *uint32  `json:"ttl_min"`
	TTLMax    *uint32  `json:"ttl_max"`
}

// Result is the comparison for one record type.
type Result struct {
	Type     Type     `json:"type"`
	Answers  []Answer `json:"answers"` // one per resolver, in resolver order
	Groups   []Group  `json:"groups"`  // answered resolvers grouped by answer, largest group first
	Answered int      `json:"answered"`
	Failed   int      `json:"failed"`
	Agree    bool     `json:"agree"` // every resolver that answered gave the same answer
	// Conflict is a disagreement that fails the check: on whether a record
	// exists, or on NS, MX, TXT or CNAME values; on A or AAAA values only
	// with Strict.
	Conflict bool `json:"conflict"`
}

// Report is the result of Check.
type Report struct {
	Domain    string     `json:"domain"` // FQDN with the trailing dot
	Resolvers []Resolver `json:"resolvers"`
	Strict    bool       `json:"strict"`
	Results   []Result   `json:"results"`
	Conflicts int        `json:"conflicts"` // record types with a Conflict
	// Reachable is false when no resolver replied at all (every query
	// timed out or could not be sent): the network is unreachable. A
	// SERVFAIL or REFUSED reply still counts as reached.
	Reachable bool `json:"reachable"`
}

// Options tune Check.
type Options struct {
	Types   []Type        // nil = AllTypes
	Timeout time.Duration // per query; 0 = DefaultTimeout
	Strict  bool          // A/AAAA value differences fail the check too
}

// Deps lets tests replace the network dialer.
type Deps struct {
	Dial func(ctx context.Context, network, addr string) (net.Conn, error) // nil = net.Dialer
}

// Check asks every resolver about every type, in parallel, and compares.
// domain must come from NormalizeDomain. Failed resolvers are warnings;
// A/AAAA differences without Strict are warnings too.
func Check(ctx context.Context, d Deps, domain string, resolvers []Resolver, opts Options) (Report, []string, error) {
	name, err := dnsmessage.NewName(domain)
	if err != nil {
		return Report{}, nil, fmt.Errorf("%s: %w", domain, err)
	}
	types := opts.Types
	if len(types) == 0 {
		types = AllTypes
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	dial := d.Dial
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}

	rep := Report{Domain: domain, Resolvers: resolvers, Strict: opts.Strict, Results: make([]Result, len(types))}
	for i, t := range types {
		rep.Results[i] = Result{Type: t, Answers: make([]Answer, len(resolvers))}
	}

	// One goroutine per (type, resolver): each writes only its own Answer,
	// so no lock is needed. A WaitGroup, not errgroup: a failure must not
	// cancel the other queries.
	var wg sync.WaitGroup
	for ti, t := range types {
		for ri, r := range resolvers {
			wg.Go(func() {
				rep.Results[ti].Answers[ri] = ask(ctx, dial, r, name, t, timeout)
			})
		}
	}
	wg.Wait()

	var warnings []string
	for i := range rep.Results {
		res := &rep.Results[i]
		compare(res, opts.Strict)
		for _, a := range res.Answers {
			// Any DNS reply, SERVFAIL included, proves the network works.
			if a.Status != StatusTimeout && a.Status != StatusError {
				rep.Reachable = true
			}
		}
		if res.Conflict {
			rep.Conflicts++
		} else if !res.Agree {
			warnings = append(warnings, fmt.Sprintf("%s: resolvers return different addresses (normal for CDNs and geo-DNS; --strict fails on it)", res.Type))
		}
	}
	warnings = append(warnings, failedResolverWarnings(rep)...)
	return rep, warnings, nil
}

// ask runs one query with its own timeout.
func ask(ctx context.Context, dial dialFunc, r Resolver, name dnsmessage.Name, t Type, timeout time.Duration) Answer {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	start := time.Now()
	rp, err := exchange(ctx, dial, r.Address, name, wireTypes[t])
	a := Answer{Resolver: r.Label(), Values: []string{}, Ms: ms(time.Since(start))}
	switch {
	case err != nil && isTimeout(err):
		a.Status, a.Error = StatusTimeout, "no answer within "+timeout.String()
	case err != nil:
		a.Status, a.Error = StatusError, err.Error()
	default:
		a.Status, a.TCP = rcodeName(rp.rcode), rp.tcp
		if a.Status == StatusNoError {
			a.Values = rp.values
			if len(rp.values) > 0 {
				ttl := rp.ttl
				a.TTL = &ttl
			}
		}
	}
	return a
}

// compare groups the answers and decides agreement and conflict.
func compare(res *Result, strict bool) {
	index := map[string]int{} // answer key -> position in res.Groups
	for _, a := range res.Answers {
		if !a.answered() {
			res.Failed++
			continue
		}
		res.Answered++
		key := strings.Join(a.Values, "\n")
		gi, ok := index[key]
		if !ok {
			gi = len(res.Groups)
			index[key] = gi
			res.Groups = append(res.Groups, Group{Values: a.Values, Resolvers: []string{}})
		}
		g := &res.Groups[gi]
		g.Resolvers = append(g.Resolvers, a.Resolver)
		if a.TTL != nil {
			if g.TTLMin == nil || *a.TTL < *g.TTLMin {
				g.TTLMin = a.TTL
			}
			if g.TTLMax == nil || *a.TTL > *g.TTLMax {
				g.TTLMax = a.TTL
			}
		}
	}
	if res.Groups == nil {
		res.Groups = []Group{}
	}
	// Largest group first; ties keep resolver order (SortStableFunc).
	slices.SortStableFunc(res.Groups, func(x, y Group) int { return len(y.Resolvers) - len(x.Resolvers) })

	res.Agree = len(res.Groups) <= 1
	if res.Agree {
		return
	}
	exists, missing := false, false
	for _, g := range res.Groups {
		if len(g.Values) > 0 {
			exists = true
		} else {
			missing = true
		}
	}
	res.Conflict = (exists && missing) || !strictOnly(res.Type) || strict
}

// failedResolverWarnings writes one warning per resolver that failed,
// naming the types it failed for.
func failedResolverWarnings(rep Report) []string {
	var out []string
	for ri, r := range rep.Resolvers {
		var types []string
		status := ""
		for _, res := range rep.Results {
			a := res.Answers[ri]
			if a.answered() {
				continue
			}
			types = append(types, string(res.Type))
			if status == "" {
				status = a.Status
				if a.Error != "" && a.Status == StatusError {
					status = a.Error
				}
			}
		}
		if len(types) == 0 {
			continue
		}
		which := strings.Join(types, ", ")
		if len(types) == len(rep.Results) {
			which = "every query"
		}
		out = append(out, fmt.Sprintf("resolver %s (%s): %s (%s)", r.Label(), r.Address, status, which))
	}
	return out
}

// validLabelByte reports whether c may appear in a (lower-cased) DNS label:
// letters, digits, '-' and '_'.
func validLabelByte(c rune) bool {
	return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_'
}
