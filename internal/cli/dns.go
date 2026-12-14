package cli

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/output"
	dnscheck "github.com/shariffcc/toolwright/internal/tools/dns"
)

type dnsFlags struct {
	types     []string
	resolvers []string
	strict    bool
	timeout   time.Duration
	// guard, when set, refuses --resolver addresses (the MCP tool's
	// private-target rule). Configured and system resolvers are the
	// user's own choice and are not checked.
	guard func(netip.Addr) error
}

func newDNSCmd(a *app) *cobra.Command {
	var f dnsFlags
	cmd := &cobra.Command{
		Use:   "dns <domain>",
		Short: "Compare a domain's DNS records across public resolvers",
		Long: "Ask several resolvers ([dns] resolvers, or 8 public ones, plus the system\n" +
			"resolver from /etc/resolv.conf) for A, AAAA, CNAME, MX, TXT and NS records,\n" +
			"in parallel, and show which resolvers agree, with TTLs and rcodes. The\n" +
			"name is always asked as an FQDN (no search domains, never /etc/hosts).\n" +
			"Exit 3 when resolvers that answered disagree on whether a record exists,\n" +
			"or on NS, MX, TXT or CNAME; A/AAAA differences (CDNs, geo-DNS) only with\n" +
			"--strict. A resolver that fails is a warning.",
		Example: "  tw dns example.com\n  tw dns example.com --type mx,txt\n  tw dns example.com --resolver 1.1.1.1 --resolver 9.9.9.9 --strict",
		Args:    usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			stop := a.out.Spinner("asking resolvers")
			rep, warnings, err := a.dnsReport(cmd.Context(), args[0], f)
			stop()
			if err != nil {
				return err
			}
			return a.emit(result{
				Data:     rep,
				Warnings: warnings,
				Err:      dnsCheckErr(rep),
				Human:    func(r *output.Renderer) { renderDNS(r, rep) },
			})
		},
	}
	fl := cmd.Flags()
	fl.StringSliceVarP(&f.types, "type", "t", nil, "record types to compare: A, AAAA, CNAME, MX, TXT, NS (default all; comma-separated or repeated)")
	fl.StringSliceVar(&f.resolvers, "resolver", nil, "ask only these resolvers (IP or IP:port; repeatable), instead of the configured ones and the system resolver")
	fl.BoolVar(&f.strict, "strict", false, "fail (exit 3) when A/AAAA addresses differ too")
	fl.DurationVar(&f.timeout, "timeout", dnscheck.DefaultTimeout, "timeout per query")
	return cmd
}

// dnsReport is shared by `tw dns` and the MCP dns tool.
func (a *app) dnsReport(ctx context.Context, domain string, f dnsFlags) (dnscheck.Report, []string, error) {
	fqdn, err := dnscheck.NormalizeDomain(domain)
	if err != nil {
		return dnscheck.Report{}, nil, apperr.Usage("%s", err.Error())
	}
	var types []dnscheck.Type
	for _, s := range f.types {
		t, err := dnscheck.ParseType(s)
		if err != nil {
			return dnscheck.Report{}, nil, apperr.Usage("%s", err.Error())
		}
		if !slices.Contains(types, t) { // --type a,A asks once
			types = append(types, t)
		}
	}
	if f.timeout < 0 {
		return dnscheck.Report{}, nil, apperr.Usage("--timeout must be positive")
	}
	resolvers, warnings, err := a.dnsResolvers(f.resolvers, f.guard)
	if err != nil {
		return dnscheck.Report{}, nil, err
	}
	rep, more, err := dnscheck.Check(ctx, dnscheck.Deps{}, fqdn, resolvers,
		dnscheck.Options{Types: types, Timeout: f.timeout, Strict: f.strict})
	if err != nil {
		return rep, nil, apperr.Usage("%s", err.Error())
	}
	return rep, append(warnings, more...), nil
}

// dnsResolvers is --resolver when given; otherwise [dns] resolvers (or the
// built-in public list) plus the nameservers of /etc/resolv.conf.
func (a *app) dnsResolvers(override []string, guard func(netip.Addr) error) ([]dnscheck.Resolver, []string, error) {
	var out []dnscheck.Resolver
	if len(override) > 0 {
		for _, s := range override {
			r, err := dnscheck.ParseResolver(s)
			if err != nil {
				return nil, nil, apperr.Usage("--resolver: %s", err.Error())
			}
			if guard != nil {
				if err := guard(netip.MustParseAddrPort(r.Address).Addr()); err != nil {
					return nil, nil, apperr.Usage("resolver %s: %s", s, err.Error())
				}
			}
			out = append(out, r)
		}
		return out, nil, nil
	}
	cfg, err := a.config()
	if err != nil {
		return nil, nil, err
	}
	if len(cfg.DNS.Resolvers) == 0 {
		out = append(out, dnscheck.DefaultResolvers...)
	}
	for _, s := range cfg.DNS.Resolvers {
		r, err := dnscheck.ParseResolver(s)
		if err != nil {
			return nil, nil, apperr.Usage("[dns] resolvers: %s", err.Error())
		}
		out = append(out, r)
	}
	var warnings []string
	system, err := dnscheck.SystemResolvers(a.fs)
	switch {
	case err != nil:
		warnings = append(warnings, "system resolver skipped: "+err.Error())
	case len(system) == 0:
		warnings = append(warnings, "system resolver skipped: /etc/resolv.conf has no nameserver")
	}
	return append(out, system...), warnings, nil
}

// dnsCheckErr: no answer from anyone is network_unavailable (exit 1); a
// conflict between resolvers is a failed check (exit 3).
func dnsCheckErr(rep dnscheck.Report) error {
	if !rep.Reachable {
		return apperr.New(apperr.CodeNetworkUnavailable, "network unavailable: no resolver answered")
	}
	if rep.Conflicts == 0 {
		return nil
	}
	var types []string
	for _, res := range rep.Results {
		if res.Conflict {
			types = append(types, string(res.Type))
		}
	}
	return apperr.New(apperr.CodeCheckFailed, "resolvers disagree on %s for %s", strings.Join(types, ", "), rep.Domain)
}

func renderDNS(r *output.Renderer, rep dnscheck.Report) {
	r.Title(fmt.Sprintf("%s  (%d resolvers)", rep.Domain, len(rep.Resolvers)))
	var rows [][]string
	for _, res := range rep.Results {
		status := r.Status(output.LevelOK, "agree")
		switch {
		case res.Answered == 0:
			status = r.Status(output.LevelWarn, "no answer")
		case res.Conflict:
			status = r.Status(output.LevelBad, "CONFLICT")
		case !res.Agree:
			status = r.Status(output.LevelWarn, "differ")
		}
		if len(res.Groups) == 0 {
			rows = append(rows, []string{string(res.Type), status, "-", "-", "-"})
			continue
		}
		for gi, g := range res.Groups {
			values := g.Values
			if len(values) == 0 {
				values = []string{dnsNoRecord(res, g)}
			}
			for vi, v := range values {
				row := []string{"", "", shorten(v, 60), "", ""}
				if gi == 0 && vi == 0 {
					row[0], row[1] = string(res.Type), status
				}
				if vi == 0 {
					row[3], row[4] = dnsTTL(g), dnsWho(res, g)
				}
				rows = append(rows, row)
			}
		}
	}
	r.Table(output.Table{Headers: []string{"Type", "Status", "Answer", "TTL", "Resolvers"}, Rows: rows})
}

// dnsNoRecord names an empty answer: NXDOMAIN when every resolver in the
// group said the name does not exist, otherwise "(no record)".
func dnsNoRecord(res dnscheck.Result, g dnscheck.Group) string {
	in := map[string]bool{}
	for _, name := range g.Resolvers {
		in[name] = true
	}
	for _, a := range res.Answers {
		if in[a.Resolver] && a.Status != dnscheck.StatusNXDomain {
			return "(no record)"
		}
	}
	return "(NXDOMAIN)"
}

func dnsTTL(g dnscheck.Group) string {
	switch {
	case g.TTLMin == nil:
		return "-"
	case *g.TTLMin == *g.TTLMax:
		return fmt.Sprint(*g.TTLMin)
	}
	return fmt.Sprintf("%d-%d", *g.TTLMin, *g.TTLMax)
}

// dnsWho lists the resolvers of a group, or "all N" when every resolver
// that answered is in it.
func dnsWho(res dnscheck.Result, g dnscheck.Group) string {
	if len(res.Groups) == 1 && len(g.Resolvers) > 1 {
		if res.Failed > 0 {
			return fmt.Sprintf("all %d answered (%d failed)", len(g.Resolvers), res.Failed)
		}
		return fmt.Sprintf("all %d", len(g.Resolvers))
	}
	return strings.Join(g.Resolvers, ", ")
}
