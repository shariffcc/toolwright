package sys

import (
	"context"
	"testing"

	"github.com/shirou/gopsutil/v4/sensors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/platform"
)

// Healthy returns a snapshot with no problems; tests tweak copies of it.
func Healthy() Snapshot {
	return Snapshot{
		Host:   Host{Hostname: "box", OS: "Debian GNU/Linux 12 (bookworm)", Kernel: "6.1.0-18-amd64", Arch: "amd64", UptimeSeconds: 3 * 86400},
		CPU:    CPU{Model: "AMD Ryzen 7", LogicalCores: 8, UsagePercent: 12.5, LoadAvg: [3]float64{0.5, 0.4, 0.3}},
		Memory: Memory{Total: 16 << 30, Used: 6 << 30, Available: 10 << 30, UsedPercent: 37.5},
		Swap:   Memory{Total: 2 << 30, Used: 0, Available: 2 << 30},
		Disks:  []Disk{{Mount: "/", Device: "/dev/nvme0n1p2", FSType: "ext4", Total: 500 << 30, Used: 200 << 30, Free: 300 << 30, UsedPercent: 40}},
	}
}

type fakeCollector struct{ s Snapshot }

func (f fakeCollector) Collect(context.Context) (Snapshot, error) { return f.s, nil }

func TestHealthyHasNoWarnings(t *testing.T) {
	_, warnings, err := Run(context.Background(), fakeCollector{Healthy()})
	require.NoError(t, err)
	assert.Empty(t, warnings)
}

func TestAnalyzeFlagsProblems(t *testing.T) {
	s := Healthy()
	s.Swap.Total = 0
	s.Disks[0].UsedPercent = 92
	s.Memory.Available = 1 << 30 // 6.25% of 16 GiB
	s.CPU.LoadAvg[0] = 20
	s.Temperature = &Temperature{Sensor: "coretemp_package_id_0", Celsius: 91}
	s.Battery = &Battery{Percent: 9, Status: "Discharging"}

	assert.Equal(t, []string{
		"swap disabled",
		"disk / is 92% full",
		"low memory: 6% available",
		"high load: 20.00 on 8 CPUs",
		"CPU temperature 91°C (coretemp_package_id_0)",
		"battery low: 9%",
	}, Analyze(s))
}

func TestLowBatteryWhileChargingIsFine(t *testing.T) {
	s := Healthy()
	s.Battery = &Battery{Percent: 5, Status: "Charging", Charging: true}
	assert.Empty(t, Analyze(s))
}

func TestHottestPrefersCPUSensors(t *testing.T) {
	got := hottest([]sensors.TemperatureStat{
		{SensorKey: "nvme_composite", Temperature: 70},
		{SensorKey: "coretemp_package_id_0", Temperature: 55},
		{SensorKey: "bogus", Temperature: 255},
	})
	require.NotNil(t, got)
	assert.Equal(t, "coretemp_package_id_0", got.Sensor)

	got = hottest([]sensors.TemperatureStat{{SensorKey: "acpitz", Temperature: 40}})
	require.NotNil(t, got)
	assert.Equal(t, "acpitz", got.Sensor, "falls back to any sensor")
	assert.Nil(t, hottest(nil))
}

func TestReadBattery(t *testing.T) {
	fsys := platform.OSFS{Root: t.TempDir()}
	assert.Nil(t, ReadBattery(fsys), "no power_supply dir: desktop")

	write := func(p, v string) { require.NoError(t, fsys.WriteFile(p, []byte(v), 0o600)) }
	require.NoError(t, fsys.MkdirAll("/sys/class/power_supply/AC", 0o750))
	require.NoError(t, fsys.MkdirAll("/sys/class/power_supply/BAT0", 0o750))
	write("/sys/class/power_supply/AC/type", "Mains\n")
	write("/sys/class/power_supply/BAT0/type", "Battery\n")
	write("/sys/class/power_supply/BAT0/capacity", "87\n")
	write("/sys/class/power_supply/BAT0/status", "Discharging\n")

	b := ReadBattery(fsys)
	require.NotNil(t, b)
	assert.Equal(t, Battery{Name: "BAT0", Percent: 87, Status: "Discharging"}, *b)
}

func TestSystemCollectorSmoke(t *testing.T) {
	// Reads the live system: read-only, and only checks the shape.
	s, err := SystemCollector{FS: platform.OSFS{}}.Collect(context.Background())
	require.NoError(t, err)
	assert.NotEmpty(t, s.Host.Hostname)
	assert.Positive(t, s.Memory.Total)
	assert.Positive(t, s.CPU.LogicalCores)
}
