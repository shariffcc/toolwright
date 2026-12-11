package sys

import (
	"context"
	"path"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"
	"github.com/shirou/gopsutil/v4/sensors"
	"golang.org/x/sync/errgroup"

	"github.com/shariffcc/toolwright/internal/platform"
)

// SystemCollector reads the live system through gopsutil (/proc, /sys) and
// FS (os-release, battery).
type SystemCollector struct {
	FS platform.FS
}

var _ Collector = SystemCollector{}

// Collect implements Collector. The pieces are gathered concurrently: the
// CPU usage sample alone takes 250ms, so the rest runs while it waits.
func (c SystemCollector) Collect(ctx context.Context) (Snapshot, error) {
	var s Snapshot

	// errgroup runs functions in goroutines and Wait returns the first error.
	// Each goroutine writes a different field of s, so no mutex is needed.
	g, ctx := errgroup.WithContext(ctx)

	g.Go(func() error {
		info, err := host.InfoWithContext(ctx)
		if err != nil {
			return err
		}
		s.Host = Host{
			Hostname:      info.Hostname,
			Kernel:        info.KernelVersion,
			Arch:          runtime.GOARCH,
			UptimeSeconds: info.Uptime,
			BootTime:      time.Unix(int64(info.BootTime), 0).UTC(), //nolint:gosec // boot time fits in int64
		}
		if rel, err := platform.ReadOSRelease(c.FS); err == nil {
			s.Host.OS = rel.PrettyName
		}
		return nil
	})

	g.Go(func() error {
		// Optional details: failures leave zero values instead of failing.
		if infos, err := cpu.InfoWithContext(ctx); err == nil && len(infos) > 0 {
			s.CPU.Model = strings.TrimSpace(infos[0].ModelName)
		}
		if n, err := cpu.CountsWithContext(ctx, true); err == nil {
			s.CPU.LogicalCores = n
		}
		if avg, err := load.AvgWithContext(ctx); err == nil {
			s.CPU.LoadAvg = [3]float64{avg.Load1, avg.Load5, avg.Load15}
		}
		pct, err := cpu.PercentWithContext(ctx, cpuSampleInterval, false)
		if err == nil && len(pct) > 0 {
			s.CPU.UsagePercent = pct[0]
		}
		return nil
	})

	g.Go(func() error {
		vm, err := mem.VirtualMemoryWithContext(ctx)
		if err != nil {
			return err
		}
		s.Memory = Memory{Total: vm.Total, Used: vm.Used, Available: vm.Available, UsedPercent: vm.UsedPercent}
		if sw, err := mem.SwapMemoryWithContext(ctx); err == nil {
			s.Swap = Memory{Total: sw.Total, Used: sw.Used, Available: sw.Free, UsedPercent: sw.UsedPercent}
		}
		return nil
	})

	g.Go(func() error {
		s.Disks = collectDisks(ctx)
		return nil
	})

	g.Go(func() error {
		if temps, err := sensors.TemperaturesWithContext(ctx); err == nil || len(temps) > 0 {
			s.Temperature = hottest(temps)
		}
		s.Battery = ReadBattery(c.FS)
		return nil
	})

	if err := g.Wait(); err != nil {
		return s, err
	}
	return s, nil
}

// pseudoFS are filesystem types that don't hold user data.
var pseudoFS = []string{
	"tmpfs", "devtmpfs", "squashfs", "overlay", "ramfs", "efivarfs", "fuse.snapfuse",
	"autofs", "proc", "sysfs", "cgroup", "cgroup2", "nsfs", "fuse.portal",
}

func collectDisks(ctx context.Context) []Disk {
	parts, err := disk.PartitionsWithContext(ctx, false)
	if err != nil {
		return []Disk{}
	}
	// Shortest mount first, so for bind mounts of the same device we keep "/"
	// rather than e.g. "/var/snap/...".
	slices.SortFunc(parts, func(a, b disk.PartitionStat) int { return len(a.Mountpoint) - len(b.Mountpoint) })

	seen := map[string]bool{}
	disks := []Disk{}
	for _, p := range parts {
		if slices.Contains(pseudoFS, p.Fstype) || seen[p.Device] ||
			strings.HasPrefix(p.Mountpoint, "/snap/") || strings.HasPrefix(p.Mountpoint, "/var/lib/docker/") {
			continue
		}
		u, err := disk.UsageWithContext(ctx, p.Mountpoint)
		if err != nil || u.Total == 0 {
			continue
		}
		seen[p.Device] = true
		disks = append(disks, Disk{
			Mount: p.Mountpoint, Device: p.Device, FSType: p.Fstype,
			Total: u.Total, Used: u.Used, Free: u.Free, UsedPercent: u.UsedPercent,
		})
	}
	slices.SortFunc(disks, func(a, b Disk) int { return strings.Compare(a.Mount, b.Mount) })
	return disks
}

// hottest picks the highest plausible reading among CPU-related sensors,
// falling back to any sensor if none look CPU-related.
func hottest(temps []sensors.TemperatureStat) *Temperature {
	var best, bestAny *Temperature
	for _, t := range temps {
		if t.Temperature <= 0 || t.Temperature > 150 {
			continue // missing or bogus reading
		}
		cand := &Temperature{Sensor: t.SensorKey, Celsius: t.Temperature}
		if bestAny == nil || cand.Celsius > bestAny.Celsius {
			bestAny = cand
		}
		k := strings.ToLower(t.SensorKey)
		if strings.Contains(k, "coretemp") || strings.Contains(k, "k10temp") ||
			strings.Contains(k, "cpu") || strings.Contains(k, "package") || strings.Contains(k, "tctl") {
			if best == nil || cand.Celsius > best.Celsius {
				best = cand
			}
		}
	}
	if best != nil {
		return best
	}
	return bestAny
}

// ReadBattery reads the first battery in /sys/class/power_supply.
// It returns nil on desktops and servers.
func ReadBattery(fsys platform.FS) *Battery {
	const dir = "/sys/class/power_supply"
	entries, err := fsys.ReadDir(dir)
	if err != nil {
		return nil
	}
	for _, e := range entries {
		base := path.Join(dir, e.Name())
		typ, err := fsys.ReadFile(path.Join(base, "type"))
		if err != nil || strings.TrimSpace(string(typ)) != "Battery" {
			continue
		}
		capRaw, err := fsys.ReadFile(path.Join(base, "capacity"))
		if err != nil {
			continue
		}
		pct, err := strconv.Atoi(strings.TrimSpace(string(capRaw)))
		if err != nil {
			continue
		}
		status := "Unknown"
		if st, err := fsys.ReadFile(path.Join(base, "status")); err == nil {
			status = strings.TrimSpace(string(st))
		}
		return &Battery{
			Name: e.Name(), Percent: pct, Status: status,
			Charging: status == "Charging" || status == "Full" || status == "Not charging",
		}
	}
	return nil
}
