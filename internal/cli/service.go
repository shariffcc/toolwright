package cli

import (
	"context"
	"errors"
	"fmt"
	"os/user"
	"time"

	"github.com/spf13/cobra"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/systemd"
	"github.com/shariffcc/toolwright/internal/tools/service"
	"github.com/shariffcc/toolwright/internal/units"
)

type serviceFlags struct {
	user bool
	all  bool
}

func newServiceCmd(a *app) *cobra.Command {
	var f serviceFlags
	cmd := &cobra.Command{
		Use:   "service [name]",
		Short: "Failed and restarting services, or one service with its last log lines",
		Long: "Without a name: the services that need attention (failed, waiting to\n" +
			"restart, or restarted more than 3 times); --all lists every service.\n" +
			"With a name: that service's state and its last 10 log lines.\n" +
			"Exit 3 when a service has failed. Read-only. Without systemd: a warning, exit 0.",
		Args: usageArgs(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				return a.showService(cmd.Context(), args[0], f)
			}
			rep, warnings, err := a.serviceList(cmd.Context(), f)
			if err != nil {
				return err
			}
			return a.emit(result{
				Data:     rep,
				Warnings: warnings,
				Err:      serviceListCheckErr(rep),
				Human:    func(r *output.Renderer) { renderServices(r, rep) },
			})
		},
	}
	cmd.Flags().BoolVar(&f.user, "user", false, "your user services (systemctl --user) instead of the system's")
	cmd.Flags().BoolVar(&f.all, "all", false, "list every service, not only those with problems")
	return cmd
}

func (a *app) showService(ctx context.Context, name string, f serviceFlags) error {
	if f.all {
		return apperr.Usage("--all lists services; it cannot be used with a name")
	}
	det, warnings, err := a.serviceDetail(ctx, name, f.user)
	if err != nil {
		return err
	}
	return a.emit(result{
		Data:     det,
		Warnings: warnings,
		Err:      serviceDetailCheckErr(det),
		Human:    func(r *output.Renderer) { renderServiceDetail(r, det) },
	})
}

// serviceListCheckErr and serviceDetailCheckErr are the exit-3 rule, shared
// with the MCP service tool so both report the same failure.
func serviceListCheckErr(rep service.Report) error {
	if rep.Failed > 0 {
		return apperr.New(apperr.CodeCheckFailed, "%d failed service(s)", rep.Failed)
	}
	return nil
}

func serviceDetailCheckErr(det service.Detail) error {
	if det.Unit.Problem == service.ProblemFailed {
		return apperr.New(apperr.CodeCheckFailed, "%s has failed", det.Unit.Name)
	}
	return nil
}

// serviceList and serviceDetail are shared by `tw service` and the MCP
// service tool.
func (a *app) serviceList(ctx context.Context, f serviceFlags) (service.Report, []string, error) {
	d, err := a.serviceDeps(f.user)
	if err != nil {
		return service.Report{}, nil, err
	}
	return service.List(ctx, d, f.all)
}

func (a *app) serviceDetail(ctx context.Context, name string, user bool) (service.Detail, []string, error) {
	if err := service.ValidName(name); err != nil {
		return service.Detail{}, nil, apperr.Usage("%s", err.Error())
	}
	d, err := a.serviceDeps(user)
	if err != nil {
		return service.Detail{}, nil, err
	}
	det, warnings, err := service.Show(ctx, d, name)
	switch {
	case systemd.IsUnavailable(err):
		// Same rule as the list: no systemd is a warning, not a failure.
		return det, []string{"service skipped: " + err.Error()}, nil
	case errors.Is(err, systemd.ErrNotFound):
		return det, nil, apperr.Wrap(apperr.CodeNotFound, err, "no such service: %s", name)
	}
	return det, warnings, err
}

func (a *app) serviceDeps(userManager bool) (service.Deps, error) {
	scope, err := userScope(a.id, userManager)
	if err != nil {
		return service.Deps{}, err
	}
	d := service.Deps{
		Systemd:         a.systemd(scope),
		User:            userManager,
		JournalReadable: systemd.CanReadSystemJournal(),
	}
	if scope.Machine != "" {
		// The sudo user's logs are in the system journal, under their uid.
		u, err := user.Lookup(a.id.SudoUser)
		if err != nil {
			return d, fmt.Errorf("looking up %s: %w", a.id.SudoUser, err)
		}
		d.OwnerUID = u.Uid
	}
	return d, nil
}

func renderServices(r *output.Renderer, rep service.Report) {
	if !rep.Available {
		return // the warning says why
	}
	if len(rep.Units) == 0 {
		r.Success("all %d %s services are fine", rep.Total, rep.Scope)
		return
	}
	rows := make([][]string, 0, len(rep.Units))
	for _, u := range rep.Units {
		rows = append(rows, []string{
			u.Name, serviceState(r, u), fmt.Sprint(u.Restarts), memory(u.MemoryBytes), shorten(u.Description, 50),
		})
	}
	r.Table(output.Table{Headers: []string{"Service", "State", "Restarts", "Memory", "Description"}, Rows: rows})
	r.Note("%d %s services: %d failed, %d restarting", rep.Total, rep.Scope, rep.Failed, rep.Restarting)
}

func renderServiceDetail(r *output.Renderer, det service.Detail) {
	u := det.Unit
	if u.Name == "" {
		return // no systemd: the warning says why
	}
	r.Title(u.Name)
	pairs := []output.KV{
		{Key: "description", Value: u.Description},
		{Key: "state", Value: serviceState(r, u)},
	}
	if u.Result != "" && u.Result != "success" {
		pairs = append(pairs, output.KV{Key: "result", Value: u.Result})
	}
	if !u.Since.IsZero() {
		pairs = append(pairs, output.KV{Key: "since", Value: u.Since.Format(time.DateTime)})
	}
	if u.MainPID > 0 {
		pairs = append(pairs, output.KV{Key: "pid", Value: fmt.Sprint(u.MainPID)})
	}
	pairs = append(pairs,
		output.KV{Key: "restarts", Value: fmt.Sprint(u.Restarts)},
		output.KV{Key: "memory", Value: memory(u.MemoryBytes)},
	)
	r.KVs(pairs)
	if len(det.Logs) == 0 {
		return
	}
	r.Blank()
	for _, e := range det.Logs {
		line := e.Time.Format(time.DateTime) + "  " + e.Message
		if e.Priority >= 0 && e.Priority <= 3 { // emerg, alert, crit, err
			line = r.Status(output.LevelBad, line)
		} else if e.Priority == 4 { // warning
			line = r.Status(output.LevelWarn, line)
		}
		r.Line("%s", line)
	}
}

// serviceState is "active/running", colored by the problem it shows.
func serviceState(r *output.Renderer, u service.Unit) string {
	level := output.LevelNone
	switch u.Problem {
	case service.ProblemFailed:
		level = output.LevelBad
	case service.ProblemRestarting, service.ProblemRestarts:
		level = output.LevelWarn
	}
	return r.Status(level, u.Active+"/"+u.Sub)
}

// memory formats an optional byte count; "-" when systemd does not track it.
func memory(b *int64) string {
	if b == nil {
		return "-"
	}
	return units.FormatSize(*b)
}
