package cli

import (
	"context"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/config"
	"github.com/shariffcc/toolwright/internal/mcpserver"
	httpcheck "github.com/shariffcc/toolwright/internal/tools/http"
	netinfo "github.com/shariffcc/toolwright/internal/tools/net"
)

// MCP inputs of the network tools. Only read-only options: no --insecure
// for http (an agent must not be able to switch certificate checks off),
// and http's method is GET or HEAD only.
type (
	netInput struct {
		Local bool `json:"local,omitempty" jsonschema:"skip the public IP and latency checks (always on when the server runs with --offline)"`
		All   bool `json:"all,omitempty" jsonschema:"also list loopback and veth* (container) interfaces"`
	}
	dnsInput struct {
		Domain    string   `json:"domain" jsonschema:"the domain to look up, e.g. example.com"`
		Types     []string `json:"types,omitempty" jsonschema:"record types: A, AAAA, CNAME, MX, TXT, NS (default all)"`
		Resolvers []string `json:"resolvers,omitempty" jsonschema:"ask only these resolvers (IP or IP:port) instead of the configured ones and the system resolver"`
		Strict    bool     `json:"strict,omitempty" jsonschema:"fail when A/AAAA addresses differ too"`
	}
	httpInput struct {
		URL            string `json:"url" jsonschema:"the URL to check; https:// is assumed without a scheme"`
		Method         string `json:"method,omitempty" jsonschema:"GET (default) or HEAD"`
		TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"time limit for the whole check, at most 60 (default 10)"`
	}
)

// netMCPGuard is the MCP rule for http targets and dns resolvers: no
// loopback, link-local (cloud metadata at 169.254.169.254), private or
// unspecified addresses, so an agent cannot use tw to probe this machine
// or its LAN. [mcp] allow_private_targets = true lifts it (nil guard).
// The CLI never uses it.
func netMCPGuard(cfg config.Config) func(netip.Addr) error {
	if cfg.MCP.AllowPrivateTargets {
		return nil
	}
	return func(ip netip.Addr) error {
		if netinfo.PrivateTarget(ip) {
			return fmt.Errorf("%w to %s: over MCP, loopback, link-local and private addresses are refused "+
				"(set [mcp] allow_private_targets = true to allow them)", httpcheck.ErrBlocked, ip)
		}
		return nil
	}
}

// registerNetTools adds net, dns and http (PLAN.md §5.7). dns and http are
// network tools, hidden with --offline. net stays visible because its
// local half (interfaces, gateways, DNS servers) never leaves the machine:
// with --offline it is forced to local mode, whatever the input says.
func registerNetTools(srv *mcpserver.Server, t *app, cfg config.Config, offline bool) {
	guard := netMCPGuard(cfg)

	mcpserver.Add(srv, mcpserver.Spec{
		Name: "net",
		Description: "This machine's network: interfaces (state, MAC, IPv4/IPv6), default gateways, DNS servers " +
			"(behind systemd-resolved, the real upstream ones), and unless local: the public IPv4/IPv6 address " +
			"and TCP connect latency to a few hosts.",
	}, func(ctx context.Context, in netInput) mcpserver.Outcome {
		f := netFlags{local: in.Local || offline, all: in.All}
		rep, warnings, err := t.netReport(ctx, f)
		if err == nil {
			err = netCheckErr(rep)
		}
		return mcpserver.Outcome{Data: rep, Warnings: warnings, Err: err}
	})

	mcpserver.Add(srv, mcpserver.Spec{
		Name:    "dns",
		Network: true,
		Description: "Compare a domain's DNS records (A, AAAA, CNAME, MX, TXT, NS) across several public resolvers " +
			"and the system resolver: which resolvers agree, TTLs, rcodes (NOERROR, NXDOMAIN, SERVFAIL, timeout). " +
			"Fails when they disagree on whether a record exists or on NS/MX/TXT/CNAME (A/AAAA only with strict).",
	}, func(ctx context.Context, in dnsInput) mcpserver.Outcome {
		if strings.TrimSpace(in.Domain) == "" {
			return mcpserver.Outcome{Err: apperr.Usage("domain is required")}
		}
		rep, warnings, err := t.dnsReport(ctx, in.Domain, dnsFlags{types: in.Types, resolvers: in.Resolvers, strict: in.Strict, guard: guard})
		if err == nil {
			err = dnsCheckErr(rep)
		}
		return mcpserver.Outcome{Data: rep, Warnings: warnings, Err: err}
	})

	mcpserver.Add(srv, mcpserver.Spec{
		Name:    "http",
		Network: true,
		Description: "Check a URL: each redirect (up to 10), final status, timings (DNS, connect, TLS, first byte, " +
			"total), TLS version and certificate days left, key headers, and which security headers are present. " +
			"Never returns the body (size only) and never sends cookies or credentials. Fails on status >= 400.",
	}, func(ctx context.Context, in httpInput) mcpserver.Outcome {
		if strings.TrimSpace(in.URL) == "" {
			return mcpserver.Outcome{Err: apperr.Usage("url is required")}
		}
		f := httpFlags{method: in.Method, guard: guard}
		if f.method == "" {
			f.method = "GET"
		}
		if in.TimeoutSeconds > 0 {
			f.timeout = time.Duration(min(in.TimeoutSeconds, 60)) * time.Second
		}
		run, err := t.httpReport(ctx, in.URL, f)
		if err != nil {
			return mcpserver.Outcome{Err: err}
		}
		return mcpserver.Outcome{Data: run.Result, Warnings: run.Warnings, Err: run.Check}
	})
}
