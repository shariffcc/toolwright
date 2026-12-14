package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/platform"
	httpcheck "github.com/shariffcc/toolwright/internal/tools/http"
	netinfo "github.com/shariffcc/toolwright/internal/tools/net"
	"github.com/shariffcc/toolwright/internal/units"
	"github.com/shariffcc/toolwright/internal/version"
)

type httpFlags struct {
	method   string
	insecure bool
	timeout  time.Duration
	// guard, when set, is asked about every address before connecting
	// (the MCP tool's private-target rule); nil for the CLI.
	guard func(netip.Addr) error
}

// httpRun is one check's outcome: the result is shown even when the check
// failed, so the failure travels next to it instead of as the error return.
type httpRun struct {
	Result   httpcheck.Result
	Warnings []string
	Check    error // exit 3 (status ≥ 400, request failed) or network_unavailable
}

func newHTTPCmd(a *app) *cobra.Command {
	var f httpFlags
	cmd := &cobra.Command{
		Use:   "http <url>",
		Short: "Check a URL: redirects, status, timings, TLS and security headers",
		Long: "Request a URL (https:// is assumed without a scheme) and follow up to 10\n" +
			"redirects by hand, listing each. For the final response: status, timings\n" +
			"(DNS, connect, TLS, time to first byte, total), TLS version and days left\n" +
			"on the certificate, key headers, and which security headers are present.\n" +
			"The body is never printed, only its size. No cookies or credentials are\n" +
			"ever sent (credentials in the URL are removed); no proxy is used.\n" +
			"Exit 3 when the final status is 400 or more or the request failed;\n" +
			"missing security headers are warnings.",
		Example: "  tw http example.com\n  tw http https://example.com/health --method HEAD\n  tw http https://self-signed.internal --insecure",
		Args:    usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			stop := a.out.Spinner(httpSpinnerLabel(args[0]))
			run, err := a.httpReport(cmd.Context(), args[0], f)
			stop()
			if err != nil {
				return err
			}
			return a.emit(result{
				Data:     run.Result,
				Warnings: run.Warnings,
				Err:      run.Check,
				Human:    func(r *output.Renderer) { renderHTTP(r, run.Result) },
			})
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&f.method, "method", http.MethodGet, "GET or HEAD")
	fl.BoolVar(&f.insecure, "insecure", false, "do not verify the TLS certificate (never the default)")
	fl.DurationVar(&f.timeout, "timeout", httpcheck.DefaultTimeout, "time limit for the whole check, redirects included")
	return cmd
}

// httpSpinnerLabel names only the host: the raw argument may hold
// credentials or a token, and the spinner is drawn on the terminal.
func httpSpinnerLabel(raw string) string {
	if u, _, err := httpcheck.ParseURL(raw); err == nil {
		return "requesting " + u.Host
	}
	return "requesting"
}

// httpReport is shared by `tw http` and the MCP http tool. The error is
// for bad input only; a failed check is in httpRun.Check.
func (a *app) httpReport(ctx context.Context, raw string, f httpFlags) (httpRun, error) {
	method := strings.ToUpper(f.method)
	if method != http.MethodGet && method != http.MethodHead {
		return httpRun{}, apperr.Usage("--method must be GET or HEAD (got %s)", f.method)
	}
	if f.timeout < 0 {
		return httpRun{}, apperr.Usage("--timeout must be positive")
	}
	u, warnings, err := httpcheck.ParseURL(raw)
	if err != nil {
		return httpRun{}, apperr.Usage("%s", err.Error())
	}
	res, more, reqErr := httpcheck.Check(ctx, httpcheck.Deps{Guard: f.guard}, u, httpcheck.Options{
		Method: method, Insecure: f.insecure, Timeout: f.timeout,
		UserAgent: "toolwright/" + version.Short(),
	})
	return httpRun{Result: res, Warnings: append(warnings, more...), Check: httpCheckErr(res, reqErr, a.fs)}, nil
}

// httpCheckErr maps the outcome to the exit code: a target refused by
// the MCP guard is a usage error (exit 2); no network (no route, or a DNS
// failure with no default route in fsys's routing table) is
// network_unavailable (exit 1); any other failure, or a status of 400 or
// more, fails the check (exit 3).
func httpCheckErr(res httpcheck.Result, reqErr error, fsys platform.FS) error {
	switch {
	case errors.Is(reqErr, httpcheck.ErrBlocked):
		return apperr.Usage("%s", res.Error)
	case reqErr != nil && netinfo.NoNetwork(fsys, reqErr):
		return apperr.New(apperr.CodeNetworkUnavailable, "network unavailable: %s", res.Error)
	case reqErr != nil:
		return apperr.New(apperr.CodeCheckFailed, "request failed: %s", res.Error)
	case res.Status >= 400:
		return apperr.New(apperr.CodeCheckFailed, "HTTP %d %s", res.Status, http.StatusText(res.Status))
	}
	return nil
}

func renderHTTP(r *output.Renderer, res httpcheck.Result) {
	r.Title(res.Method + " " + res.URL)
	for _, h := range res.Redirects {
		r.Line("  %d  %s  ->  %s", h.Status, h.URL, h.Location)
	}
	if res.Status == 0 {
		return // no response: the error says why
	}
	level := output.LevelOK
	if res.Status >= 400 {
		level = output.LevelBad
	}
	pairs := []output.KV{{Key: "status", Value: r.Status(level, fmt.Sprintf("%d %s", res.Status, http.StatusText(res.Status))) + "  " + res.Proto}}
	if len(res.Redirects) > 0 {
		pairs = append(pairs, output.KV{Key: "final url", Value: res.FinalURL})
	}
	if t := res.Timing; t != nil {
		pairs = append(pairs, output.KV{Key: "timing", Value: fmt.Sprintf(
			"dns %.1f ms · connect %.1f ms · tls %.1f ms · first byte %.1f ms · total %.1f ms",
			t.DNSMs, t.ConnectMs, t.TLSMs, t.TTFBMs, t.TotalMs)})
	}
	if t := res.TLS; t != nil {
		days := fmt.Sprintf("certificate %d days left", t.DaysLeft)
		if !t.Verified {
			days += " (not verified)"
		}
		pairs = append(pairs, output.KV{Key: "tls", Value: t.Version + ", " + days})
	}
	body := units.FormatSize(res.BodyBytes)
	if res.BodyTruncated {
		body = "more than " + body
	}
	pairs = append(pairs,
		output.KV{Key: "server", Value: dash(res.Headers.Server)},
		output.KV{Key: "content type", Value: dash(res.Headers.ContentType)},
		output.KV{Key: "cache control", Value: dash(res.Headers.CacheControl)},
		output.KV{Key: "body", Value: body},
	)
	r.KVs(pairs)
	r.Blank()

	rows := make([][]string, 0, len(res.Security))
	for _, h := range res.Security {
		state := r.Status(output.LevelOK, "present")
		switch {
		case !h.Applies && !h.Present:
			state = r.Status(output.LevelDim, "n/a (http)")
		case !h.Present:
			state = r.Status(output.LevelWarn, "missing")
		}
		rows = append(rows, []string{h.Name, state, dash(shorten(h.Value, 50))})
	}
	r.Table(output.Table{Headers: []string{"Security header", "State", "Value"}, Rows: rows})
}
