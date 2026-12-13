package cli

import (
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/tools/ssl"
)

func newSSLCmd(a *app) *cobra.Command {
	var (
		file     string
		warnDays int
		timeout  time.Duration
	)
	cmd := &cobra.Command{
		Use:   "ssl [domain...]",
		Short: "Check TLS certificates: expiry, issuer, chain, SANs, TLS version",
		Long: "Connect to each domain and inspect its certificate. Domains come from the\n" +
			"arguments, else --file (one per line, # comments), else [ssl] domains in\n" +
			"the config. Exit code 3 if any certificate expires within --warn-days,\n" +
			"is expired or invalid, or the server can't be reached.",
		Example: "  tw ssl example.com\n  tw ssl api.example.com:8443 --warn-days 30\n  tw ssl --file domains.txt --json",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := a.config()
			if err != nil {
				return err
			}
			inputs := args
			if len(inputs) == 0 && file != "" {
				if inputs, err = ssl.ReadDomainsFile(a.fs, file); err != nil {
					return err
				}
			}
			if len(inputs) == 0 && file == "" {
				inputs = cfg.SSL.Domains
			}
			if len(inputs) == 0 {
				return apperr.Usage("no domains: pass them as arguments, use --file, or set [ssl] domains in the config")
			}
			targets, err := ssl.ParseTargets(inputs)
			if err != nil {
				return apperr.Usage("%s", err.Error())
			}

			days := cfg.SSL.WarnDays
			if cmd.Flags().Changed("warn-days") {
				if warnDays < 0 {
					return apperr.Usage("--warn-days must be 0 or more")
				}
				days = warnDays
			}

			stop := a.out.Spinner("checking certificates")
			report := ssl.Check(cmd.Context(), ssl.Deps{}, targets, ssl.Options{WarnDays: days, Timeout: timeout})
			stop()

			return a.emit(result{
				Data:  report,
				Err:   sslCheckErr(report),
				Human: func(r *output.Renderer) { renderSSL(r, report) },
			})
		},
	}
	f := cmd.Flags()
	f.StringVar(&file, "file", "", "read domains from a file (one per line)")
	f.IntVar(&warnDays, "warn-days", 14, "fail when a certificate expires within this many days (overrides [ssl] warn_days)")
	f.DurationVar(&timeout, "timeout", ssl.DefaultTimeout, "connection timeout per domain")
	return cmd
}

// sslCheckErr is the exit-3 error of a failed check (shared with MCP).
func sslCheckErr(report ssl.Report) error {
	if !report.Failed() {
		return nil
	}
	bad := len(report.Certificates) - report.Counts[ssl.StatusOK]
	return apperr.New(apperr.CodeCheckFailed, "%d of %d certificate(s) need attention", bad, len(report.Certificates))
}

func renderSSL(r *output.Renderer, rep ssl.Report) {
	rows := make([][]string, 0, len(rep.Certificates))
	var notes []string
	for _, c := range rep.Certificates {
		days, expires := "-", "-"
		if !c.NotAfter.IsZero() {
			days = strconv.Itoa(c.DaysLeft)
			expires = c.NotAfter.UTC().Format("2006-01-02")
		}
		rows = append(rows, []string{
			c.Domain, r.Status(sslLevel(c.Status), string(c.Status)), days, expires, dash(c.Issuer), dash(c.TLSVersion),
		})
		switch {
		case c.Error != "":
			notes = append(notes, c.Domain+": "+c.Error)
		case c.ChainError != "":
			notes = append(notes, c.Domain+": "+c.ChainError)
		}
	}
	r.Table(output.Table{Headers: []string{"Domain", "Status", "Days", "Expires", "Issuer", "TLS"}, Rows: rows})
	for _, n := range notes {
		r.Line("  %s", r.Status(output.LevelDim, n))
	}
}

func sslLevel(s ssl.Status) output.Level {
	switch s {
	case ssl.StatusOK:
		return output.LevelOK
	case ssl.StatusExpiring:
		return output.LevelWarn
	default:
		return output.LevelBad
	}
}
