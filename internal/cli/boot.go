package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/systemd"
	"github.com/shariffcc/toolwright/internal/tools/boot"
)

func newBootCmd(a *app) *cobra.Command {
	var top int
	cmd := &cobra.Command{
		Use:   "boot",
		Short: "Why startup is slow: boot phases, slowest units, critical chain",
		Long: "Show how long the last boot took (firmware, loader, kernel, userspace),\n" +
			"the units that took longest to start, and the chain of units the default\n" +
			"target waited for. Read-only. Without systemd: a warning, exit 0.",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			stop := a.out.Spinner("asking systemd-analyze")
			rep, warnings, err := a.bootReport(cmd.Context(), top)
			stop()
			if err != nil {
				return err
			}
			return a.emit(result{
				Data:     rep,
				Warnings: warnings,
				Human:    func(r *output.Renderer) { renderBoot(r, rep) },
			})
		},
	}
	cmd.Flags().IntVar(&top, "top", boot.DefaultTop, "how many of the slowest units to show")
	return cmd
}

// bootReport is shared by `tw boot` and the MCP boot tool.
func (a *app) bootReport(ctx context.Context, top int) (boot.Report, []string, error) {
	if top < 1 {
		return boot.Report{}, nil, apperr.Usage("--top must be at least 1")
	}
	return boot.Run(ctx, a.systemd(systemd.Scope{}), boot.Options{Top: top})
}

// systemd returns a client for the given scope, using the app's runner and
// filesystem (fakes in tests).
func (a *app) systemd(scope systemd.Scope) systemd.Client {
	return systemd.Client{Runner: a.runner, FS: a.fs, Scope: scope}
}

// userScope picks the systemd manager. Under sudo, a plain --user would
// reach root's manager (or fail to connect), so --user means the invoking
// user's manager through --machine. Root itself has no user services worth
// listing, so --user as root without sudo is a usage error.
func userScope(id platform.Identity, user bool) (systemd.Scope, error) {
	switch {
	case !user:
		return systemd.Scope{}, nil
	case id.SudoUser != "":
		return systemd.Scope{User: true, Machine: id.SudoUser + "@.host"}, nil
	case id.IsRoot:
		return systemd.Scope{}, apperr.Usage("--user as root: run it as your own user, or with sudo from your account")
	}
	return systemd.Scope{User: true}, nil
}

func renderBoot(r *output.Renderer, rep boot.Report) {
	if !rep.Available {
		return // the warning says why
	}
	r.Title("Boot took " + msString(rep.TotalMS))
	var phases []output.KV
	for _, p := range []struct {
		name string
		ms   int64
	}{
		{"firmware", rep.FirmwareMS}, {"loader", rep.LoaderMS}, {"kernel", rep.KernelMS},
		{"initrd", rep.InitrdMS}, {"userspace", rep.UserspaceMS},
	} {
		if p.ms > 0 { // containers and some machines skip phases
			phases = append(phases, output.KV{Key: p.name, Value: msString(p.ms)})
		}
	}
	if rep.Target != "" {
		phases = append(phases, output.KV{Key: "target", Value: fmt.Sprintf("%s after %s in userspace", rep.Target, msString(rep.TargetAtMS))})
	}
	r.KVs(phases)

	if len(rep.Slowest) > 0 {
		r.Blank()
		rows := make([][]string, 0, len(rep.Slowest))
		for _, u := range rep.Slowest {
			rows = append(rows, []string{msString(u.TookMS), u.Unit})
		}
		r.Table(output.Table{Headers: []string{"Took", "Slowest units"}, Rows: rows})
	}

	if len(rep.Chain) > 0 {
		r.Blank()
		r.Line("Critical chain (@ became active, + took to start):")
		for _, l := range rep.Chain {
			line := strings.Repeat("  ", l.Depth) + l.Unit + " @" + msString(l.AtMS)
			if l.TookMS > 0 {
				line += " " + r.Status(output.LevelWarn, "+"+msString(l.TookMS))
			}
			r.Line("%s", line)
		}
	}
}

// msString shows milliseconds the way Go prints durations: "298ms", "1.2s",
// "1m9.8s".
func msString(ms int64) string { return (time.Duration(ms) * time.Millisecond).String() }
