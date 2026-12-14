package share

import (
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"

	netinfo "github.com/shariffcc/toolwright/internal/tools/net"
)

// rtfUp is the RTF_UP flag of /proc/net/route: the route is usable.
const rtfUp = 0x1

// DefaultRouteInterface returns the interface of the IPv4 default route
// in /proc/net/route (destination and mask 0), the lowest metric winning.
func DefaultRouteInterface(procNetRoute []byte) (string, error) {
	best, bestMetric := "", int64(-1)
	for i, line := range strings.Split(string(procNetRoute), "\n") {
		f := strings.Fields(line)
		if i == 0 || len(f) < 8 {
			continue // the header, or a short line
		}
		flags, err := strconv.ParseUint(f[3], 16, 32)
		if err != nil || flags&rtfUp == 0 || f[1] != "00000000" || f[7] != "00000000" {
			continue
		}
		metric, err := strconv.ParseInt(f[6], 10, 64)
		if err != nil {
			continue
		}
		if bestMetric < 0 || metric < bestMetric {
			best, bestMetric = f[0], metric
		}
	}
	if best == "" {
		return "", errors.New("no IPv4 default route")
	}
	return best, nil
}

// LANAddress picks the address to bind: the first IPv4 address of the
// default-route interface. Never 0.0.0.0: only that one network sees the
// share.
func LANAddress(procNetRoute []byte, ifaces []netinfo.RawInterface) (netip.Addr, error) {
	name, err := DefaultRouteInterface(procNetRoute)
	if err != nil {
		return netip.Addr{}, err
	}
	for _, i := range ifaces {
		if i.Name != name {
			continue
		}
		for _, p := range i.Addrs {
			if a := p.Addr(); a.Is4() && !a.IsLinkLocalUnicast() {
				return a, nil
			}
		}
	}
	return netip.Addr{}, fmt.Errorf("the default-route interface %s has no IPv4 address", name)
}

// ParseBind checks a --bind address: an IP address, but never an
// "all interfaces" one (0.0.0.0 or ::).
func ParseBind(s string) (netip.Addr, error) {
	a, err := netip.ParseAddr(strings.Trim(s, "[]"))
	if err != nil {
		return netip.Addr{}, fmt.Errorf("--bind %q is not an IP address", s)
	}
	// Unmap first: "::ffff:0.0.0.0" is 0.0.0.0 written as IPv6.
	a = a.Unmap()
	if a.IsUnspecified() {
		return netip.Addr{}, fmt.Errorf("--bind %s would share on every network: give one address (e.g. 127.0.0.1 or your LAN address)", s)
	}
	return a, nil
}
