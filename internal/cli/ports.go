package cli

import (
	"os"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/dockerx"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/tools/ports"
)

func newPortsCmd(a *app) *cobra.Command {
	var all bool
	cmd := &cobra.Command{
		Use:   "ports [port]",
		Short: "List listening ports with their process, user and container",
		Long: "List listening TCP/UDP sockets with the owning process, user and docker\n" +
			"container. Give a port to see only what holds it. Processes of other\n" +
			"users are only visible with sudo.",
		Example: "  tw ports\n  tw ports 3000\n  tw ports --all\n  tw ports kill 3000",
		Args:    usageArgs(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts := ports.Options{All: all}
			if len(args) == 1 {
				p, err := parsePort(args[0])
				if err != nil {
					return err
				}
				opts.Port = p
			}
			res, warnings, err := ports.List(cmd.Context(), a.portsDeps(), opts)
			if err != nil {
				return err
			}
			return a.emit(result{
				Data:     res,
				Warnings: warnings,
				Human:    func(r *output.Renderer) { renderPorts(r, res, opts) },
			})
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "include established and other non-listening sockets")
	cmd.AddCommand(newPortsKillCmd(a))
	return cmd
}

func newPortsKillCmd(a *app) *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:   "kill <port>",
		Short: "Stop the process listening on a port",
		Long: "Send SIGTERM (or SIGKILL with --force) to the process listening on a\n" +
			"port, after showing the plan and asking for confirmation. PID 1, kernel\n" +
			"threads, tw itself and docker-published ports are never signalled.",
		Example: "  tw ports kill 3000\n  tw ports kill 3000 --dry-run\n  tw ports kill 3000 --force --yes",
		Args:    usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			port, err := parsePort(args[0])
			if err != nil {
				return err
			}
			plan, run, err := ports.PlanKill(cmd.Context(), ports.KillDeps{
				Deps:        a.portsDeps(),
				Killer:      ports.SystemKiller{},
				WaitTimeout: 3 * time.Second,
			}, ports.KillOptions{Port: port, Force: force, SelfPID: os.Getpid()})
			if err != nil {
				return err
			}
			return a.runPlan(cmd.Context(), plan, run, false)
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "send SIGKILL instead of SIGTERM")
	return cmd
}

func (a *app) portsDeps() ports.Deps {
	return ports.Deps{
		FS:         a.fs,
		Docker:     dockerx.New(dockerx.SocketFromEnv(a.getenv)),
		LookupUser: ports.SystemUserLookup(),
	}
}

// parsePort validates a port argument (1-65535) as a usage error.
func parsePort(s string) (int, error) {
	p, err := strconv.Atoi(s)
	if err != nil || p < 1 || p > 65535 {
		return 0, apperr.Usage("invalid port %q (expected 1-65535)", s)
	}
	return p, nil
}

func renderPorts(r *output.Renderer, res ports.Result, opts ports.Options) {
	if len(res.Sockets) == 0 {
		if opts.Port != 0 {
			r.Note("nothing is listening on port %d", opts.Port)
		} else {
			r.Note("no listening sockets found")
		}
		return
	}
	headers := []string{"Proto", "Address", "Port", "PID", "Process", "User", "Container"}
	if opts.All {
		headers = append(headers, "State", "Remote")
	}
	rows := make([][]string, 0, len(res.Sockets))
	for _, s := range res.Sockets {
		pid, process := "-", s.Process
		if s.PID != 0 {
			pid = strconv.Itoa(s.PID)
		} else {
			process = r.Status(output.LevelDim, "?")
		}
		row := []string{s.Proto, s.Address, strconv.Itoa(s.Port), pid, process, s.User, dash(s.Container)}
		if opts.All {
			remote := "-"
			if s.RemotePort != 0 {
				remote = s.RemoteAddress + ":" + strconv.Itoa(s.RemotePort)
			}
			row = append(row, s.State, remote)
		}
		rows = append(rows, row)
	}
	r.Table(output.Table{Headers: headers, Rows: rows})
}

// dash shows "-" for empty table cells so columns stay readable.
func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
