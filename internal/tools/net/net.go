// Package netinfo reports this machine's network setup: interfaces,
// default gateways and DNS servers (all read locally), and optionally its
// public IP addresses and the latency to a few well-known hosts (which
// leave the machine). It only reads; it never changes anything.
//
// The package is called netinfo, not net, so it does not shadow the
// standard library's net package in files that import both.
package netinfo

import (
	"context"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/shariffcc/toolwright/internal/platform"
)

// DefaultTimeout bounds each remote check (one public IP lookup, one
// latency target).
const DefaultTimeout = 3 * time.Second

// Interface is one network interface.
type Interface struct {
	Name     string   `json:"name"`
	State    string   `json:"state"` // up, down, dormant, unknown, ... (from /sys/class/net/<name>/operstate)
	MAC      string   `json:"mac,omitempty"`
	MTU      int      `json:"mtu"`
	IPv4     []string `json:"ipv4"` // CIDR, e.g. 192.168.1.20/24
	IPv6     []string `json:"ipv6"`
	Loopback bool     `json:"loopback,omitempty"`
}

// Gateway is one default route.
type Gateway struct {
	Family    string `json:"family"` // ipv4 or ipv6
	Address   string `json:"address"`
	Interface string `json:"interface"`
	Metric    int64  `json:"metric"`
}

// Upstream is a set of DNS servers systemd-resolved forwards to, for one
// link or for all of them ("global").
type Upstream struct {
	Scope   string   `json:"scope"` // "global" or an interface name
	Servers []string `json:"servers"`
}

// DNS is what /etc/resolv.conf says, plus systemd-resolved's real
// upstream servers when resolv.conf only points at its local stub.
type DNS struct {
	Servers  []string   `json:"servers"`  // nameserver lines of /etc/resolv.conf
	Search   []string   `json:"search"`   // search domains
	Stub     bool       `json:"stub"`     // the servers are systemd-resolved's local stub (127.0.0.53)
	Upstream []Upstream `json:"upstream"` // from `resolvectl dns`; empty when not behind the stub
}

// PublicIP is the address the internet sees for one IP family.
type PublicIP struct {
	Family  string `json:"family"` // ipv4 or ipv6
	Address string `json:"address,omitempty"`
	Source  string `json:"source"` // the URL that was asked
	Error   string `json:"error,omitempty"`
}

// Latency is the TCP connect time to one host:port (no ICMP, so no root).
type Latency struct {
	Target string   `json:"target"`
	Ms     *float64 `json:"ms"` // null when the connection failed
	Error  string   `json:"error,omitempty"`
}

// Report is the result of Collect.
type Report struct {
	Interfaces []Interface `json:"interfaces"`
	Gateways   []Gateway   `json:"gateways"`
	DNS        DNS         `json:"dns"`
	Local      bool        `json:"local"` // remote checks were skipped (--local, or MCP --offline)
	Public     []PublicIP  `json:"public"`
	Latency    []Latency   `json:"latency"`
	// RemoteOK counts the remote checks that worked. With at least one
	// remote check and RemoteOK == 0 the network is unreachable.
	RemoteOK     int `json:"remote_ok"`
	RemoteFailed int `json:"remote_failed"`
}

// Offline reports whether remote checks ran and every one of them failed.
func (r Report) Offline() bool {
	return !r.Local && r.RemoteOK == 0 && r.RemoteFailed > 0
}

// Options select what Collect does.
type Options struct {
	Local          bool          // skip everything that leaves the machine
	All            bool          // also list loopback and veth* interfaces
	PublicIPURL    string        // "" skips the IPv4 lookup
	PublicIP6URL   string        // "" skips the IPv6 lookup
	LatencyTargets []string      // host:port
	Timeout        time.Duration // per remote check; 0 = DefaultTimeout
	UserAgent      string        // sent to the public IP services
}

// Deps is how Collect reaches the system. Tests replace each part.
type Deps struct {
	FS     platform.FS
	Runner platform.Runner
	// Interfaces lists the raw interfaces; nil means SystemInterfaces.
	Interfaces func() ([]RawInterface, error)
	// Dial opens network connections (latency and public IP lookups);
	// nil means a net.Dialer.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
}

// Collect gathers the report. Local parts that fail become warnings; the
// remote parts run in parallel, each with its own timeout, and a failure
// is recorded in the item and as a warning. The returned error is only
// for a local failure nothing could be shown for (listing interfaces).
func Collect(ctx context.Context, d Deps, opts Options) (Report, []string, error) {
	var warnings []string
	rep := Report{Local: opts.Local, Public: []PublicIP{}, Latency: []Latency{}}

	ifaces, err := listInterfaces(d, opts.All)
	if err != nil {
		return rep, nil, err
	}
	rep.Interfaces = ifaces

	gws, w := readGateways(d.FS)
	rep.Gateways = gws
	warnings = append(warnings, w...)

	dns, w := readDNS(ctx, d)
	rep.DNS = dns
	warnings = append(warnings, w...)

	if opts.Local {
		return rep, warnings, nil
	}
	rep.Public, rep.Latency = remote(ctx, d, opts)
	for _, p := range rep.Public {
		if p.Error != "" {
			rep.RemoteFailed++
			warnings = append(warnings, "public "+p.Family+": "+p.Error)
		} else {
			rep.RemoteOK++
		}
	}
	for _, l := range rep.Latency {
		if l.Error != "" {
			rep.RemoteFailed++
			warnings = append(warnings, "latency to "+l.Target+": "+l.Error)
		} else {
			rep.RemoteOK++
		}
	}
	return rep, warnings, nil
}

// remote runs the public IP lookups and the latency checks in parallel.
// A plain WaitGroup (not errgroup) because one failure must not cancel
// the others: each result is kept, failed or not.
func remote(ctx context.Context, d Deps, opts Options) ([]PublicIP, []Latency) {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	dial := d.Dial
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}

	var public []PublicIP
	if opts.PublicIPURL != "" {
		public = append(public, PublicIP{Family: "ipv4", Source: opts.PublicIPURL})
	}
	if opts.PublicIP6URL != "" {
		public = append(public, PublicIP{Family: "ipv6", Source: opts.PublicIP6URL})
	}
	latency := make([]Latency, len(opts.LatencyTargets))

	var wg sync.WaitGroup
	// Each goroutine writes only its own slice element, so no mutex is needed.
	for i := range public {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			addr, err := lookupPublicIP(ctx, dial, public[i].Family, public[i].Source, opts.UserAgent)
			if err != nil {
				public[i].Error = describe(err)
				return
			}
			public[i].Address = addr
		})
	}
	for i, target := range opts.LatencyTargets {
		latency[i].Target = target
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			start := time.Now()
			conn, err := dial(ctx, "tcp", target)
			if err != nil {
				latency[i].Error = describe(err)
				return
			}
			ms := roundMs(time.Since(start))
			_ = conn.Close()
			latency[i].Ms = &ms
		})
	}
	wg.Wait()
	if public == nil {
		public = []PublicIP{}
	}
	return public, latency
}

// lookupPublicIP asks a "what is my IP" service over one IP family only:
// the dialer is forced to tcp4 or tcp6, so the answer is the address of
// that family (an IPv6-less machine fails the ipv6 lookup quickly).
func lookupPublicIP(ctx context.Context, dial func(context.Context, string, string) (net.Conn, error), family, url, ua string) (string, error) {
	network := "tcp4"
	if family == "ipv6" {
		network = "tcp6"
	}
	client := &http.Client{
		Transport: &http.Transport{
			Proxy: nil, // measure the machine's own address, not a proxy's
			DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
				return dial(ctx, network, addr)
			},
			DisableKeepAlives: true,
		},
		// No redirects: these services answer directly.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	if ua != "" {
		req.Header.Set("User-Agent", ua)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	return parsePublicIP(resp, family)
}

// describe turns an error into a short message: "timeout" for deadlines,
// otherwise the error text.
func describe(err error) string {
	if IsTimeout(err) {
		return "timeout"
	}
	if Unreachable(err) {
		return "network unreachable"
	}
	return err.Error()
}

// roundMs is a duration in milliseconds with one decimal.
func roundMs(d time.Duration) float64 {
	return float64(d.Microseconds()/100) / 10
}

// hiddenByDefault reports whether an interface is left out without --all:
// loopback and the host ends of container links (veth*), which can number
// in the dozens on a Docker host.
func hiddenByDefault(i Interface) bool {
	return i.Loopback || strings.HasPrefix(i.Name, "veth")
}

// listInterfaces converts the raw interfaces and reads each one's state.
func listInterfaces(d Deps, all bool) ([]Interface, error) {
	list := d.Interfaces
	if list == nil {
		list = SystemInterfaces
	}
	raw, err := list()
	if err != nil {
		return nil, err
	}
	out := make([]Interface, 0, len(raw))
	for _, r := range raw {
		i := Interface{
			Name: r.Name, MTU: r.MTU, MAC: r.MAC, Loopback: r.Loopback,
			State: operState(d.FS, r), IPv4: []string{}, IPv6: []string{},
		}
		for _, p := range r.Addrs {
			if p.Addr().Is4() || p.Addr().Is4In6() {
				i.IPv4 = append(i.IPv4, p.String())
			} else {
				i.IPv6 = append(i.IPv6, p.String())
			}
		}
		if !all && hiddenByDefault(i) {
			continue
		}
		out = append(out, i)
	}
	return out, nil
}

// operState reads the kernel's operational state ("up", "down",
// "dormant", "unknown"; loopback is always "unknown"). Without sysfs it
// falls back to the interface flags.
func operState(fsys platform.FS, r RawInterface) string {
	if fsys != nil {
		if b, err := fsys.ReadFile("/sys/class/net/" + r.Name + "/operstate"); err == nil {
			if s := strings.TrimSpace(string(b)); s != "" {
				return s
			}
		}
	}
	if r.Up {
		return "up"
	}
	return "down"
}
