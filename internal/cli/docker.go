package cli

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/shariffcc/toolwright/internal/dockerx"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/tools/docker"
	"github.com/shariffcc/toolwright/internal/units"
)

func newDockerCmd(a *app) *cobra.Command {
	return &cobra.Command{
		Use:   "docker",
		Short: "Containers with health, restarts, CPU and memory; images, volumes and disk use",
		Long: "Show every container (problems first: unhealthy, restarting, crashed),\n" +
			"with CPU and memory for running ones, then images, volumes, networks and\n" +
			"the disk Docker uses. Read-only. Without a Docker socket: a warning, exit 0.",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			stop := a.out.Spinner("asking the Docker daemon")
			rep, warnings, err := a.dockerReport(cmd.Context())
			stop()
			if err != nil {
				return err
			}
			return a.emit(result{
				Data:     rep,
				Warnings: warnings,
				Human:    func(r *output.Renderer) { renderDocker(r, rep) },
			})
		},
	}
}

// dockerReport is shared by `tw docker` and the MCP docker tool.
func (a *app) dockerReport(ctx context.Context) (docker.Report, []string, error) {
	return docker.Run(ctx, docker.Deps{Daemon: dockerx.New(dockerx.SocketFromEnv(a.getenv)), FS: a.fs})
}

func renderDocker(r *output.Renderer, rep docker.Report) {
	if !rep.Available {
		return // the warning says why
	}
	title := fmt.Sprintf("%d container(s), %d running", len(rep.Containers), rep.Running)
	if rep.Problems > 0 {
		title += ", " + r.Status(output.LevelBad, fmt.Sprintf("%d with problems", rep.Problems))
	}
	r.Title(title)
	if len(rep.Containers) > 0 {
		rows := make([][]string, 0, len(rep.Containers))
		for _, c := range rep.Containers {
			cpu, mem := "-", "-"
			if s := c.Stats; s != nil {
				if s.CPUKnown {
					cpu = fmt.Sprintf("%.1f", s.CPUPercent)
				}
				mem = units.FormatSize(s.MemUsage)
			}
			logs := "-"
			switch {
			case c.LogBytes != nil:
				logs = units.FormatSize(*c.LogBytes)
			case c.LogNeedsRoot:
				logs = "needs sudo"
			}
			rows = append(rows, []string{
				c.Name, shorten(c.Image, 30), containerState(r, c), fmt.Sprint(c.Restarts), cpu, mem, logs, publishedPorts(c.Ports),
			})
		}
		r.Table(output.Table{Headers: []string{"Name", "Image", "State", "Restarts", "CPU%", "Mem", "Log", "Ports"}, Rows: rows})
	}

	var kv []output.KV
	kv = append(kv, output.KV{Key: "images", Value: fmt.Sprintf("%d (%d dangling, %s)",
		rep.Images.Count, rep.Images.Dangling, units.FormatSize(rep.Images.DanglingBytes))})
	kv = append(kv, output.KV{Key: "volumes", Value: fmt.Sprintf("%d (%d unused, %s)",
		rep.Volumes.Count, rep.Volumes.Unused, units.FormatSize(rep.Volumes.UnusedBytes))})
	if len(rep.Networks) > 0 {
		names := make([]string, 0, len(rep.Networks))
		for _, n := range rep.Networks {
			names = append(names, n.Name)
		}
		kv = append(kv, output.KV{Key: "networks", Value: strings.Join(names, ", ")})
	}
	if d := rep.Disk; d != nil {
		kv = append(kv, output.KV{Key: "disk", Value: fmt.Sprintf("images %s, containers %s, volumes %s, build cache %s",
			units.FormatSize(d.ImagesBytes), units.FormatSize(d.ContainersBytes),
			units.FormatSize(d.VolumesBytes), units.FormatSize(d.BuildCacheBytes))})
	}
	r.Blank()
	r.KVs(kv)
}

// containerState is the state plus health, colored by the problem.
func containerState(r *output.Renderer, c docker.Container) string {
	s := c.State
	switch {
	case c.Health != "":
		s += " (" + c.Health + ")"
	case c.State == "exited":
		s += fmt.Sprintf(" (%d)", c.ExitCode)
	}
	if c.Problem == docker.ProblemOOMKilled {
		s += " out of memory"
	}
	level := output.LevelNone
	switch c.Problem {
	case docker.ProblemUnhealthy, docker.ProblemExited, docker.ProblemOOMKilled, docker.ProblemDead:
		level = output.LevelBad
	case docker.ProblemRestarting:
		level = output.LevelWarn
	}
	return r.Status(level, s)
}

// publishedPorts lists the ports published on the host, "8080->80/tcp",
// once even when Docker reports them for IPv4 and IPv6.
func publishedPorts(ports []dockerx.ContainerPort) string {
	var out []string
	for _, p := range ports {
		if p.PublicPort == 0 {
			continue
		}
		s := fmt.Sprintf("%d->%d/%s", p.PublicPort, p.PrivatePort, p.Proto)
		if p.IP != "" && p.IP != "0.0.0.0" && p.IP != "::" {
			s = p.IP + ":" + s // bound to one address only: worth showing
		}
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return "-"
	}
	return strings.Join(out, ", ")
}
