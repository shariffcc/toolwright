// Package sys takes a snapshot of the machine (host, CPU, memory, disks,
// temperature, battery) and flags common problems.
package sys

import (
	"context"
	"fmt"
	"time"
)

// Snapshot is the result of `tw sys`.
type Snapshot struct {
	Host        Host         `json:"host"`
	CPU         CPU          `json:"cpu"`
	Memory      Memory       `json:"memory"`
	Swap        Memory       `json:"swap"`
	Disks       []Disk       `json:"disks"`
	Temperature *Temperature `json:"temperature"` // nil when no sensor is readable
	Battery     *Battery     `json:"battery"`     // nil on machines without one
}

// Host describes the machine and OS.
type Host struct {
	Hostname      string    `json:"hostname"`
	OS            string    `json:"os"`
	Kernel        string    `json:"kernel"`
	Arch          string    `json:"arch"`
	UptimeSeconds uint64    `json:"uptime_seconds"`
	BootTime      time.Time `json:"boot_time"`
}

// CPU describes processor model and load.
type CPU struct {
	Model        string     `json:"model"`
	LogicalCores int        `json:"logical_cores"`
	UsagePercent float64    `json:"usage_percent"`
	LoadAvg      [3]float64 `json:"load_avg"` // 1, 5, 15 minutes
}

// Memory is used for both RAM and swap.
type Memory struct {
	Total       uint64  `json:"total_bytes"`
	Used        uint64  `json:"used_bytes"`
	Available   uint64  `json:"available_bytes"`
	UsedPercent float64 `json:"used_percent"`
}

// Disk is one mounted filesystem.
type Disk struct {
	Mount       string  `json:"mount"`
	Device      string  `json:"device"`
	FSType      string  `json:"fs_type"`
	Total       uint64  `json:"total_bytes"`
	Used        uint64  `json:"used_bytes"`
	Free        uint64  `json:"free_bytes"`
	UsedPercent float64 `json:"used_percent"`
}

// Temperature is the hottest CPU-ish sensor.
type Temperature struct {
	Sensor  string  `json:"sensor"`
	Celsius float64 `json:"celsius"`
}

// Battery is the primary battery's state.
type Battery struct {
	Name     string `json:"name"`
	Percent  int    `json:"percent"`
	Status   string `json:"status"` // Charging, Discharging, Full, ...
	Charging bool   `json:"charging"`
}

// Collector gathers a snapshot. The real implementation reads /proc and /sys
// via gopsutil; tests use a fake that returns fixed data.
type Collector interface {
	Collect(ctx context.Context) (Snapshot, error)
}

// Thresholds for warnings. Exported so docs and tests can refer to them.
const (
	DiskWarnPercent   = 90.0
	MemLowPercent     = 10.0 // available RAM below this % of total
	LoadPerCoreWarn   = 2.0  // 1-minute load above cores × this
	TempWarnCelsius   = 85.0
	BatteryLowPercent = 15
	cpuSampleInterval = 250 * time.Millisecond // how long CPU usage is measured
)

// Run collects a snapshot and analyses it. Warnings are informational:
// `tw sys` still exits 0 (PLAN.md §5.1).
func Run(ctx context.Context, c Collector) (Snapshot, []string, error) {
	s, err := c.Collect(ctx)
	if err != nil {
		return s, nil, err
	}
	return s, Analyze(s), nil
}

// Analyze returns human-readable warnings for a snapshot.
func Analyze(s Snapshot) []string {
	var w []string
	if s.Swap.Total == 0 {
		w = append(w, "swap disabled")
	}
	for _, d := range s.Disks {
		if d.UsedPercent >= DiskWarnPercent {
			w = append(w, fmt.Sprintf("disk %s is %.0f%% full", d.Mount, d.UsedPercent))
		}
	}
	if s.Memory.Total > 0 {
		avail := float64(s.Memory.Available) / float64(s.Memory.Total) * 100
		if avail < MemLowPercent {
			w = append(w, fmt.Sprintf("low memory: %.0f%% available", avail))
		}
	}
	if cores := s.CPU.LogicalCores; cores > 0 && s.CPU.LoadAvg[0] > float64(cores)*LoadPerCoreWarn {
		w = append(w, fmt.Sprintf("high load: %.2f on %d CPUs", s.CPU.LoadAvg[0], cores))
	}
	if t := s.Temperature; t != nil && t.Celsius >= TempWarnCelsius {
		w = append(w, fmt.Sprintf("CPU temperature %.0f°C (%s)", t.Celsius, t.Sensor))
	}
	if b := s.Battery; b != nil && !b.Charging && b.Percent < BatteryLowPercent {
		w = append(w, fmt.Sprintf("battery low: %d%%", b.Percent))
	}
	return w
}
