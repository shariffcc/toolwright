package cli

import (
	"context"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/output"
	netinfo "github.com/shariffcc/toolwright/internal/tools/net"
	"github.com/shariffcc/toolwright/internal/version"
)

type netFlags struct {
	local bool
	all   bool
}

func newNetCmd(a *app) *cobra.Command {
	var f netFlags
	cmd := &cobra.Command{
		Use:   "net",
		Short: "Interfaces, gateways, DNS servers, public IP and latency",
		Long: "Show this machine's network: interfaces (state, MAC, addresses), default\n" +
			"gateways, DNS servers (behind systemd-resolved, the real upstream ones),\n" +
			"the public IPv4/IPv6 address ([net] public_ip_url, public_ip6_url) and\n" +
			"the TCP connect time to [net] latency_targets. The remote checks run in\n" +
			"parallel, 3 s each; --local skips everything that leaves the machine.\n" +
			"A failed remote check is a warning; when every one fails, the error is\n" +
			"network_unavailable (exit 1) and the local parts are still shown.",
		Example: "  tw net\n  tw net --local\n  tw net --json",
		Args:    usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			stop := func() {}
			if !f.local {
				stop = a.out.Spinner("checking the network")
			}
			rep, warnings, err := a.netReport(cmd.Context(), f)
			stop()
			if err != nil {
				return err
			}
			return a.emit(result{
				Data:     rep,
				Warnings: warnings,
				Err:      netCheckErr(rep),
				Human:    func(r *output.Renderer) { renderNet(r, rep) },
			})
		},
	}
	cmd.Flags().BoolVar(&f.local, "local", false, "skip the public IP and latency checks (nothing leaves the machine)")
	cmd.Flags().BoolVar(&f.all, "all", false, "also list loopback and veth* (container) interfaces")
	return cmd
}

// netReport is shared by `tw net` and the MCP net tool.
func (a *app) netReport(ctx context.Context, f netFlags) (netinfo.Report, []string, error) {
	cfg, err := a.config()
	if err != nil {
		return netinfo.Report{}, nil, err
	}
	return netinfo.Collect(ctx, netinfo.Deps{FS: a.fs, Runner: a.runner}, netinfo.Options{
		Local:          f.local,
		All:            f.all,
		PublicIPURL:    cfg.Net.PublicIPURL,
		PublicIP6URL:   cfg.Net.PublicIP6URL,
		LatencyTargets: cfg.Net.LatencyTargets,
		UserAgent:      "toolwright/" + version.Short(),
	})
}

// netCheckErr: when every remote check failed the network is unreachable.
// Some failing (often IPv6 alone) is only a warning.
func netCheckErr(rep netinfo.Report) error {
	if rep.Offline() {
		return apperr.New(apperr.CodeNetworkUnavailable,
			"network unavailable: every remote check failed (the local parts are shown; --local skips the remote checks)")
	}
	return nil
}

func renderNet(r *output.Renderer, rep netinfo.Report) {
	rows := make([][]string, 0, len(rep.Interfaces))
	for _, i := range rep.Interfaces {
		state := r.Status(output.LevelNone, i.State)
		switch i.State {
		case "up":
			state = r.Status(output.LevelOK, i.State)
		case "down", "lowerlayerdown":
			state = r.Status(output.LevelDim, i.State)
		}
		rows = append(rows, []string{i.Name, state, dash(i.MAC), dash(strings.Join(i.IPv4, ", ")), dash(strings.Join(i.IPv6, ", "))})
	}
	r.Table(output.Table{Headers: []string{"Interface", "State", "MAC", "IPv4", "IPv6"}, Rows: rows})
	r.Blank()

	var gws []string
	for _, g := range rep.Gateways {
		gws = append(gws, g.Address+" ("+g.Interface+")")
	}
	pairs := []output.KV{{Key: "gateway", Value: dash(strings.Join(gws, ", "))}}

	dns := strings.Join(rep.DNS.Servers, ", ")
	if rep.DNS.Stub {
		dns += " (systemd-resolved stub)"
	}
	pairs = append(pairs, output.KV{Key: "dns", Value: dash(dns)})
	if len(rep.DNS.Upstream) > 0 {
		var ups []string
		for _, u := range rep.DNS.Upstream {
			ups = append(ups, strings.Join(u.Servers, ", ")+" ("+u.Scope+")")
		}
		pairs = append(pairs, output.KV{Key: "upstream", Value: strings.Join(ups, "; ")})
	}
	if len(rep.DNS.Search) > 0 {
		pairs = append(pairs, output.KV{Key: "search", Value: strings.Join(rep.DNS.Search, " ")})
	}

	if rep.Local {
		pairs = append(pairs, output.KV{Key: "public ip", Value: r.Status(output.LevelDim, "skipped (local only)")})
		r.KVs(pairs)
		return
	}
	for _, p := range rep.Public {
		v := p.Address
		if p.Error != "" {
			v = r.Status(output.LevelWarn, "failed")
		}
		pairs = append(pairs, output.KV{Key: "public " + p.Family, Value: v})
	}
	var lat []string
	for _, l := range rep.Latency {
		v := r.Status(output.LevelWarn, "failed")
		if l.Ms != nil {
			v = fmt.Sprintf("%.1f ms", *l.Ms)
		}
		lat = append(lat, l.Target+" "+v)
	}
	if len(lat) > 0 {
		pairs = append(pairs, output.KV{Key: "latency", Value: strings.Join(lat, ", ")})
	}
	r.KVs(pairs)
}
