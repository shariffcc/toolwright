package netinfo

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"syscall"

	"github.com/shariffcc/toolwright/internal/platform"
)

// RawInterface is what the kernel says about an interface, before tw adds
// its state. Tests build these by hand instead of reading the host.
type RawInterface struct {
	Name     string
	MTU      int
	MAC      string
	Up       bool
	Loopback bool
	Addrs    []netip.Prefix
}

// SystemInterfaces lists this machine's interfaces with the standard
// library (netlink under the hood), in kernel index order.
func SystemInterfaces() ([]RawInterface, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("listing network interfaces: %w", err)
	}
	out := make([]RawInterface, 0, len(ifaces))
	for _, i := range ifaces {
		r := RawInterface{
			Name: i.Name, MTU: i.MTU, MAC: i.HardwareAddr.String(),
			Up: i.Flags&net.FlagUp != 0, Loopback: i.Flags&net.FlagLoopback != 0,
		}
		addrs, err := i.Addrs()
		if err == nil {
			for _, a := range addrs {
				// Addrs returns *net.IPNet values behind the net.Addr
				// interface; the type assertion gets at the IP and mask.
				ipnet, ok := a.(*net.IPNet)
				if !ok {
					continue
				}
				ip, ok := netip.AddrFromSlice(ipnet.IP)
				if !ok {
					continue
				}
				ones, _ := ipnet.Mask.Size()
				r.Addrs = append(r.Addrs, netip.PrefixFrom(ip.Unmap(), ones))
			}
		}
		out = append(out, r)
	}
	return out, nil
}

// readGateways reads the default routes. A missing file (no IPv6, or no
// /proc in a sandbox) is skipped quietly; a file that cannot be read for
// another reason is a warning.
func readGateways(fsys platform.FS) ([]Gateway, []string) {
	var warnings []string
	gws := []Gateway{}
	if b, err := fsys.ReadFile("/proc/net/route"); err == nil {
		gws = append(gws, parseRoute(b)...)
	} else if !errors.Is(err, fs.ErrNotExist) {
		warnings = append(warnings, "gateways: "+err.Error())
	}
	if b, err := fsys.ReadFile("/proc/net/ipv6_route"); err == nil {
		gws = append(gws, parseIPv6Route(b)...)
	} else if !errors.Is(err, fs.ErrNotExist) {
		warnings = append(warnings, "ipv6 gateways: "+err.Error())
	}
	return gws, warnings
}

// rtfGateway is the RTF_GATEWAY route flag: the route goes through a router.
const rtfGateway = 0x2

// parseRoute reads /proc/net/route:
//
//	Iface  Destination  Gateway   Flags  RefCnt  Use  Metric  Mask      MTU ...
//	eth0   00000000     0101A8C0  0003   0       0    100     00000000  0 ...
//
// The addresses are 32-bit hex numbers in the kernel's byte order, which
// is little-endian on every machine Debian runs tw on (amd64, arm64), so
// "0101A8C0" is 192.168.1.1. A default route has destination and mask 0.
func parseRoute(b []byte) []Gateway {
	var out []Gateway
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Scan() // header line
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 8 || f[1] != "00000000" || f[7] != "00000000" {
			continue
		}
		flags, err := strconv.ParseUint(f[3], 16, 32)
		if err != nil || flags&rtfGateway == 0 {
			continue
		}
		raw, err := hex.DecodeString(f[2])
		if err != nil || len(raw) != 4 {
			continue
		}
		var ip [4]byte
		binary.BigEndian.PutUint32(ip[:], binary.LittleEndian.Uint32(raw))
		metric, _ := strconv.ParseInt(f[6], 10, 64)
		out = append(out, Gateway{Family: "ipv4", Address: netip.AddrFrom4(ip).String(), Interface: f[0], Metric: metric})
	}
	return out
}

// rtfReject marks an unreachable (blackhole) route.
const rtfReject = 0x0200

// parseIPv6Route reads /proc/net/ipv6_route, one route per line:
//
//	dest(32 hex) dest_len src(32 hex) src_len next_hop(32 hex) metric refcnt use flags iface
//
// Here the addresses are plain big-endian hex. A default route has
// destination :: and length 0; entries on lo or without a next hop are
// the kernel's "unreachable" defaults, not gateways.
func parseIPv6Route(b []byte) []Gateway {
	var out []Gateway
	zero := strings.Repeat("0", 32)
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 10 || f[0] != zero || f[1] != "00" || f[4] == zero || f[9] == "lo" {
			continue
		}
		if flags, err := strconv.ParseUint(f[8], 16, 32); err != nil || flags&rtfReject != 0 {
			continue
		}
		raw, err := hex.DecodeString(f[4])
		if err != nil || len(raw) != 16 {
			continue
		}
		metric, _ := strconv.ParseInt(f[5], 16, 64)
		out = append(out, Gateway{
			Family: "ipv6", Address: netip.AddrFrom16([16]byte(raw)).String(),
			Interface: f[9], Metric: metric,
		})
	}
	return out
}

// stubAddrs are systemd-resolved's local listeners: 127.0.0.53 is the
// usual stub, 127.0.0.54 the "proxy" one.
var stubAddrs = []string{"127.0.0.53", "127.0.0.54"}

// readDNS reads /etc/resolv.conf and, behind the systemd-resolved stub,
// asks resolvectl for the real upstream servers.
func readDNS(ctx context.Context, d Deps) (DNS, []string) {
	dns := DNS{Servers: []string{}, Search: []string{}, Upstream: []Upstream{}}
	b, err := d.FS.ReadFile("/etc/resolv.conf")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return dns, []string{"dns: /etc/resolv.conf does not exist"}
		}
		return dns, []string{"dns: " + err.Error()}
	}
	conf := ParseResolvConf(b)
	dns.Servers, dns.Search = conf.Nameservers, conf.Search
	for _, s := range dns.Servers {
		for _, stub := range stubAddrs {
			if s == stub {
				dns.Stub = true
			}
		}
	}
	if !dns.Stub || d.Runner == nil {
		return dns, nil
	}
	if _, err := d.Runner.LookPath("resolvectl"); err != nil {
		return dns, []string{"dns: resolv.conf points at the systemd-resolved stub, but resolvectl is not installed to show the real servers"}
	}
	out, err := d.Runner.Output(ctx, platform.Cmd{
		Name: "resolvectl", Args: []string{"dns"},
		Env:    []string{"LC_ALL=C"},
		Detach: true, // it may ask polkit or a pager for nothing; never let it touch the terminal
	})
	if err != nil {
		return dns, []string{"dns: resolvectl dns: " + err.Error()}
	}
	dns.Upstream = parseResolvectlDNS(out)
	return dns, nil
}

// ResolvConf is the part of /etc/resolv.conf tw uses.
type ResolvConf struct {
	Nameservers []string
	Search      []string
}

// ParseResolvConf reads nameserver, search and domain lines. Comments
// start with # or ;. The last search or domain line wins, as in glibc.
func ParseResolvConf(b []byte) ResolvConf {
	conf := ResolvConf{Nameservers: []string{}, Search: []string{}}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		f := strings.Fields(line)
		switch {
		case f[0] == "nameserver" && len(f) >= 2:
			// glibc accepts "fe80::1%eth0"; keep the zone, it is part of the address.
			if _, err := netip.ParseAddr(f[1]); err == nil {
				conf.Nameservers = append(conf.Nameservers, f[1])
			}
		case f[0] == "search" || f[0] == "domain":
			conf.Search = append([]string{}, f[1:]...)
		}
	}
	return conf
}

// parseResolvectlDNS reads `resolvectl dns`:
//
//	Global: 1.1.1.1#cloudflare-dns.com
//	Link 2 (enp3s0): 192.168.1.1 fe80::1%enp3s0
//	Link 3 (wlan0):
//
// "#name" is the DNS-over-TLS server name and is dropped. Scopes without
// servers are left out.
func parseResolvectlDNS(b []byte) []Upstream {
	out := []Upstream{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		head, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		var scope string
		switch {
		case head == "Global":
			scope = "global"
		case strings.HasPrefix(head, "Link "):
			// "Link 2 (enp3s0)" -> "enp3s0"
			lp, rp := strings.Index(head, "("), strings.LastIndex(head, ")")
			if lp < 0 || rp < lp {
				continue
			}
			scope = head[lp+1 : rp]
		default:
			continue
		}
		var servers []string
		for _, s := range strings.Fields(rest) {
			s, _, _ = strings.Cut(s, "#")
			servers = append(servers, s)
		}
		if len(servers) > 0 {
			out = append(out, Upstream{Scope: scope, Servers: servers})
		}
	}
	return out
}

// parsePublicIP checks the service's answer: a 200 whose body is one IP
// address of the expected family. The body is capped, so a misconfigured
// URL pointing at a big page cannot use much memory.
func parsePublicIP(resp *http.Response, family string) (string, error) {
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s answered %s", resp.Request.URL.Host, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256))
	if err != nil {
		return "", err
	}
	text := strings.TrimSpace(string(body))
	ip, err := netip.ParseAddr(text)
	if err != nil {
		return "", fmt.Errorf("%s did not answer with an IP address", resp.Request.URL.Host)
	}
	ip = ip.Unmap()
	if (family == "ipv4") != ip.Is4() {
		return "", fmt.Errorf("%s answered %s, not an %s address", resp.Request.URL.Host, ip, family)
	}
	return ip.String(), nil
}

// IsTimeout reports whether err is a deadline or network timeout.
func IsTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// Unreachable reports whether err means "this machine has no network
// path at all": no route (ENETUNREACH), no usable source address
// (EADDRNOTAVAIL, e.g. no IPv6 address for an IPv6 destination), or a
// DNS lookup that timed out (no DNS server could be reached). A host
// that refuses the connection, a server that times out, and a lookup
// that fails with "server misbehaving" (a SERVFAIL, which is also what
// a broken domain gets) are not "unreachable": they fail the check.
// It is shared by tw net, http and version --check.
func Unreachable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EADDRNOTAVAIL) {
		return true
	}
	var de *net.DNSError
	if errors.As(err, &de) {
		return !de.IsNotFound && de.IsTimeout
	}
	return false
}

// HasDefaultRoute reports whether the routing table has a default route
// (IPv4 or IPv6, through a gateway or straight out of an interface such
// as a VPN tunnel). known is false when /proc/net/route cannot be read,
// so the answer is unknown.
func HasDefaultRoute(fsys platform.FS) (has, known bool) {
	b, err := fsys.ReadFile("/proc/net/route")
	if err != nil {
		return false, false
	}
	if defaultRoute4(b) {
		return true, true
	}
	// No IPv6 file means no IPv6 stack: no IPv6 default route.
	if b6, err := fsys.ReadFile("/proc/net/ipv6_route"); err == nil && defaultRoute6(b6) {
		return true, true
	}
	return false, true
}

// rtfUp marks a usable route.
const rtfUp = 0x1

func defaultRoute4(b []byte) bool {
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Scan() // header line
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 8 || f[1] != "00000000" || f[7] != "00000000" {
			continue
		}
		if flags, err := strconv.ParseUint(f[3], 16, 32); err == nil && flags&rtfUp != 0 {
			return true
		}
	}
	return false
}

func defaultRoute6(b []byte) bool {
	zero := strings.Repeat("0", 32)
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 10 || f[0] != zero || f[1] != "00" || f[9] == "lo" {
			continue
		}
		if flags, err := strconv.ParseUint(f[8], 16, 32); err == nil && flags&rtfUp != 0 && flags&rtfReject == 0 {
			return true
		}
	}
	return false
}

// NoNetwork reports whether a failed request means the machine is
// offline: Unreachable(err), or a DNS failure or timeout while the
// routing table has no default route. The second case covers the
// systemd-resolved stub, which still answers locally when offline, with
// a SERVFAIL ("server misbehaving") that alone would look like a broken
// domain. A refused connection is never "no network": something answered.
func NoNetwork(fsys platform.FS, err error) bool {
	if err == nil {
		return false
	}
	if Unreachable(err) {
		return true
	}
	var de *net.DNSError
	if !errors.As(err, &de) && !IsTimeout(err) {
		return false
	}
	if de != nil && de.IsNotFound {
		return false // NXDOMAIN: a DNS server answered
	}
	has, known := HasDefaultRoute(fsys)
	return known && !has
}

// PrivateTarget reports whether ip is an address an MCP client must not
// make tw reach by default: loopback, link-local (169.254.0.0/16 holds
// cloud metadata services; fe80::/10), private (RFC 1918, ULA fc00::/7)
// or unspecified (0.0.0.0, ::, which connect to this machine).
func PrivateTarget(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsPrivate() || ip.IsUnspecified()
}
