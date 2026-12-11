package cli

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/tools/sys"
	"github.com/shariffcc/toolwright/internal/units"
)

func newSysCmd(a *app) *cobra.Command {
	return &cobra.Command{
		Use:   "sys",
		Short: "Snapshot of host, CPU, memory, disks, temperature and battery",
		Long: "Show a one-screen snapshot of the machine and flag common issues\n" +
			"(swap disabled, disks over 90%, low memory, high load, heat, low battery).\n" +
			"Warnings are informational: the exit code stays 0.",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			stop := a.out.Spinner("collecting system info")
			snap, warnings, err := sys.Run(cmd.Context(), sys.SystemCollector{FS: a.fs})
			stop()
			if err != nil {
				return err
			}
			return a.emit(result{
				Data:     snap,
				Warnings: warnings,
				Human:    func(r *output.Renderer) { renderSys(r, snap) },
			})
		},
	}
}

func renderSys(r *output.Renderer, s sys.Snapshot) {
	title := s.Host.Hostname
	if s.Host.OS != "" {
		title += " · " + s.Host.OS
	}
	r.Title(title)

	kv := []output.KV{
		{Key: "kernel", Value: fmt.Sprintf("%s (%s)", s.Host.Kernel, s.Host.Arch)},
		{Key: "uptime", Value: units.FormatAge(time.Duration(s.Host.UptimeSeconds) * time.Second)}, //nolint:gosec // uptime fits
		{Key: "cpu", Value: fmt.Sprintf("%s · %d cores · %s · load %.2f %.2f %.2f",
			s.CPU.Model, s.CPU.LogicalCores, percent(r, s.CPU.UsagePercent),
			s.CPU.LoadAvg[0], s.CPU.LoadAvg[1], s.CPU.LoadAvg[2])},
		{Key: "memory", Value: usage(r, s.Memory)},
	}
	if s.Swap.Total == 0 {
		kv = append(kv, output.KV{Key: "swap", Value: r.Status(output.LevelWarn, "disabled")})
	} else {
		kv = append(kv, output.KV{Key: "swap", Value: usage(r, s.Swap)})
	}
	if t := s.Temperature; t != nil {
		level := output.LevelNone
		if t.Celsius >= sys.TempWarnCelsius {
			level = output.LevelBad
		}
		kv = append(kv, output.KV{Key: "temp", Value: r.Status(level, fmt.Sprintf("%.0f°C", t.Celsius)) + " (" + t.Sensor + ")"})
	}
	if b := s.Battery; b != nil {
		kv = append(kv, output.KV{Key: "battery", Value: fmt.Sprintf("%d%% %s", b.Percent, b.Status)})
	}
	r.KVs(kv)

	if len(s.Disks) == 0 {
		return
	}
	r.Blank()
	rows := make([][]string, 0, len(s.Disks))
	for _, d := range s.Disks {
		rows = append(rows, []string{
			d.Mount, d.FSType,
			units.FormatSize(int64(d.Total)), units.FormatSize(int64(d.Used)), units.FormatSize(int64(d.Free)), //nolint:gosec // sizes fit in int64
			percent(r, d.UsedPercent),
		})
	}
	r.Table(output.Table{Headers: []string{"Mount", "FS", "Size", "Used", "Free", "Use%"}, Rows: rows})
}

func usage(r *output.Renderer, m sys.Memory) string {
	return fmt.Sprintf("%s / %s (%s)",
		units.FormatSize(int64(m.Used)), units.FormatSize(int64(m.Total)), percent(r, m.UsedPercent)) //nolint:gosec // sizes fit
}

// percent colors a usage percentage: ≥90 red, ≥75 yellow.
func percent(r *output.Renderer, p float64) string {
	level := output.LevelNone
	switch {
	case p >= 90:
		level = output.LevelBad
	case p >= 75:
		level = output.LevelWarn
	}
	return r.Status(level, fmt.Sprintf("%.0f%%", p))
}
