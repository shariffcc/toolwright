package cli

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/tools/ports"
	"github.com/shariffcc/toolwright/internal/tools/proc"
	"github.com/shariffcc/toolwright/internal/units"
)

// procFlags are shared by `tw proc` and the MCP proc tool.
type procFlags struct {
	sort string
	top  int
	all  bool
}

func newProcCmd(a *app) *cobra.Command {
	f := procFlags{sort: proc.SortCPU, top: proc.DefaultTop}
	cmd := &cobra.Command{
		Use:   "proc [query]",
		Short: "Top processes by CPU or memory",
		Long: "List the processes using the most CPU (measured over half a second, not\n" +
			"since they started) or memory. A query filters by name and command line,\n" +
			"case-insensitively, letters in order (\"ngx\" finds nginx), best matches first.\n" +
			"CPU% is per CPU: 200% means two CPUs fully busy.",
		Args: usageArgs(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			query := ""
			if len(args) == 1 {
				query = args[0]
			}
			stop := a.out.Spinner("sampling CPU use")
			rep, err := a.procReport(cmd.Context(), query, f)
			stop()
			if err != nil {
				return err
			}
			return a.emit(result{Data: rep, Human: func(r *output.Renderer) { renderProc(r, rep, time.Now()) }})
		},
	}
	cmd.Flags().StringVar(&f.sort, "sort", proc.SortCPU, "sort by cpu or mem")
	cmd.Flags().IntVar(&f.top, "top", proc.DefaultTop, "how many processes to show")
	cmd.Flags().BoolVar(&f.all, "all", false, "show every matching process (no --top limit)")
	cmd.AddCommand(newProcKillCmd(a))
	return cmd
}

// newProcKillCmd is `tw proc kill`. It is CLI only: the MCP proc tool lists
// processes and never signals them.
func newProcKillCmd(a *app) *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:   "kill <pid|name>",
		Short: "Stop a process by PID or exact name (with confirmation)",
		Long: "Send SIGTERM (or SIGKILL with --force) to a process, after showing the\n" +
			"plan and asking for confirmation, then wait up to 3 s and report whether\n" +
			"it exited. A name must equal the process name or the executable's base\n" +
			"name exactly; every process with that name is one action. PID 1, kernel\n" +
			"threads and tw itself are never signalled, and a PID that now belongs to\n" +
			"a different program is left alone. Use `tw proc -- kill` to list\n" +
			"processes named kill.",
		Example: "  tw proc kill 4242\n  tw proc kill node --dry-run\n  tw proc kill node --force --yes",
		Args:    usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			plan, run, err := proc.PlanKill(cmd.Context(), proc.KillDeps{
				FS:          a.fs,
				Killer:      ports.SystemKiller{},
				LookupUser:  ports.SystemUserLookup(),
				WaitTimeout: proc.DefaultWaitTimeout,
			}, proc.KillOptions{Target: args[0], Force: force, Self: os.Getpid()})
			if err != nil {
				return err
			}
			// Several processes can share a name: let the user pick.
			return a.runPlan(cmd.Context(), plan, run, true)
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "send SIGKILL instead of SIGTERM")
	return cmd
}

// procReport is shared by `tw proc` and the MCP proc tool.
func (a *app) procReport(ctx context.Context, query string, f procFlags) (proc.Report, error) {
	if f.sort != proc.SortCPU && f.sort != proc.SortMem {
		return proc.Report{}, apperr.Usage("--sort must be cpu or mem")
	}
	if f.top < 1 {
		return proc.Report{}, apperr.Usage("--top must be at least 1")
	}
	return proc.Run(ctx, proc.Deps{
		FS: a.fs, LookupUser: ports.SystemUserLookup(), PageSize: os.Getpagesize(), Self: os.Getpid(),
	}, proc.Options{Query: query, Sort: f.sort, Top: f.top, All: f.all})
}

func renderProc(r *output.Renderer, rep proc.Report, now time.Time) {
	if len(rep.Processes) == 0 {
		r.Note("no matching processes")
		return
	}
	rows := make([][]string, 0, len(rep.Processes))
	for _, p := range rep.Processes {
		command := p.Command
		if command == "" {
			command = "[" + p.Name + "]" // kernel threads have no command line, like ps shows them
		}
		rows = append(rows, []string{
			fmt.Sprint(p.PID), p.User, cpuPercent(r, p.CPUPercent), units.FormatSize(p.RSSBytes),
			fmt.Sprintf("%.1f%%", p.MemPercent), units.FormatAge(now.Sub(p.Started)), shorten(command, 70),
		})
	}
	r.Table(output.Table{Headers: []string{"PID", "User", "CPU%", "RSS", "Mem%", "Age", "Command"}, Rows: rows})
	if len(rep.Processes) < rep.Matched {
		r.Note("%d of %d processes (--top, --all)", len(rep.Processes), rep.Matched)
	}
}

// cpuPercent colors a per-CPU percentage: one full CPU or more is notable.
func cpuPercent(r *output.Renderer, p float64) string {
	level := output.LevelNone
	if p >= 90 {
		level = output.LevelWarn
	}
	return r.Status(level, fmt.Sprintf("%.1f", p))
}

// shorten cuts s to at most n runes, ending in "…".
func shorten(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n-1]) + "…"
}
