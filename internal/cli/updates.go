package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/tools/updates"
	"github.com/shariffcc/toolwright/internal/units"
)

func newUpdatesCmd(a *app) *cobra.Command {
	return &cobra.Command{
		Use:   "updates",
		Short: "Pending package updates, security first, without touching the network",
		Long: "Show what `apt upgrade` would install, which of it are security updates,\n" +
			"held packages and whether a reboot is needed. Offline: tw never runs\n" +
			"`apt update`, it says how old apt's package lists are instead. Works\n" +
			"without root. Exit 3 when security updates are pending or a reboot is required.",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			stop := a.out.Spinner("asking apt")
			rep, warnings, err := a.updatesReport(cmd.Context())
			stop()
			if err != nil {
				return err
			}
			now := time.Now()
			return a.emit(result{
				Data:     rep,
				Warnings: warnings,
				Err:      updatesCheckErr(rep),
				Human:    func(r *output.Renderer) { renderUpdates(r, rep, now) },
			})
		},
	}
}

// updatesReport is shared by `tw updates` and the MCP updates tool.
func (a *app) updatesReport(ctx context.Context) (updates.Report, []string, error) {
	return updates.Run(ctx, updates.Deps{FS: a.fs, Runner: a.runner, Now: time.Now()})
}

// updatesCheckErr is exit 3 for pending security updates or a required
// reboot; the MCP updates tool reports the same failure.
func updatesCheckErr(rep updates.Report) error {
	var why []string
	if rep.Security > 0 {
		why = append(why, fmt.Sprintf("%d security update(s) pending", rep.Security))
	}
	if rep.RebootRequired {
		why = append(why, "a reboot is required")
	}
	if len(why) == 0 {
		return nil
	}
	return apperr.New(apperr.CodeCheckFailed, "%s", strings.Join(why, ", "))
}

func renderUpdates(r *output.Renderer, rep updates.Report, now time.Time) {
	if !rep.Available {
		return // the warning says why
	}
	var kv []output.KV
	if !rep.ListsUpdated.IsZero() {
		kv = append(kv, output.KV{Key: "lists updated", Value: units.FormatAge(now.Sub(rep.ListsUpdated)) + " ago"})
	}
	if len(rep.Held) > 0 {
		kv = append(kv, output.KV{Key: "held", Value: strings.Join(rep.Held, ", ")})
	}
	if len(rep.Phased) > 0 {
		kv = append(kv, output.KV{Key: "phasing", Value: fmt.Sprintf("%d deferred by Ubuntu's phased rollout", len(rep.Phased))})
	}
	if len(rep.Removals) > 0 {
		kv = append(kv, output.KV{Key: "would remove", Value: strings.Join(rep.Removals, ", ")})
	}
	if rep.RebootRequired {
		value := r.Status(output.LevelBad, "required")
		if len(rep.RebootPackages) > 0 {
			value += " (" + strings.Join(rep.RebootPackages, ", ") + ")"
		}
		kv = append(kv, output.KV{Key: "reboot", Value: value})
	}

	if len(rep.Upgrades) == 0 {
		r.Success("no updates pending")
		r.KVs(kv)
		return
	}
	r.Title(fmt.Sprintf("%d update(s) pending, %d security", len(rep.Upgrades), rep.Security))
	r.KVs(kv)
	rows := make([][]string, 0, len(rep.Upgrades))
	for _, p := range rep.Upgrades {
		current, security := p.Current, ""
		if current == "" {
			current = "(new)"
		}
		if p.Security {
			security = r.Status(output.LevelBad, "security")
		}
		rows = append(rows, []string{p.Name, current, p.Version, security, suites(p.Origins)})
	}
	r.Table(output.Table{Headers: []string{"Package", "Installed", "New", "", "From"}, Rows: rows})
}

// suites shortens "Ubuntu:24.04/noble-security" to "noble-security".
func suites(origins []string) string {
	out := make([]string, 0, len(origins))
	for _, o := range origins {
		if _, suite, ok := strings.Cut(o, "/"); ok {
			o = suite
		}
		out = append(out, o)
	}
	return strings.Join(out, ", ")
}
