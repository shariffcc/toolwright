package cli

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/testutil"
	"github.com/shariffcc/toolwright/internal/tools/sys"
)

// plainRenderer captures plain-mode output, which is what golden files store.
func plainRenderer() (*output.Renderer, *bytes.Buffer) {
	var buf bytes.Buffer
	return output.New(output.Options{Mode: output.ModePlain, Stdout: &buf, Stderr: &bytes.Buffer{}}), &buf
}

func TestRenderSysGolden(t *testing.T) {
	r, buf := plainRenderer()
	renderSys(r, sys.Snapshot{
		Host:        sys.Host{Hostname: "box", OS: "Debian GNU/Linux 12 (bookworm)", Kernel: "6.1.0-18-amd64", Arch: "amd64", UptimeSeconds: 3*86400 + 600},
		CPU:         sys.CPU{Model: "AMD Ryzen 7 5800U", LogicalCores: 16, UsagePercent: 12.4, LoadAvg: [3]float64{0.52, 0.41, 0.3}},
		Memory:      sys.Memory{Total: 16 << 30, Used: 6 << 30, UsedPercent: 37.5},
		Swap:        sys.Memory{},
		Disks:       []sys.Disk{{Mount: "/", FSType: "ext4", Total: 500 << 30, Used: 460 << 30, Free: 40 << 30, UsedPercent: 92}},
		Temperature: &sys.Temperature{Sensor: "k10temp_tctl", Celsius: 48},
		Battery:     &sys.Battery{Name: "BAT0", Percent: 81, Status: "Discharging"},
	})
	testutil.Golden(t, "sys_plain", buf.Bytes())
}

func TestDisplayTargetShortensDockerIDs(t *testing.T) {
	full := "c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00"
	assert.Equal(t, "c0ffee00c0ff", displayTarget(full))
	assert.Equal(t, "c0ffee00c0ff", displayTarget("sha256:"+full))
	assert.Equal(t, "/home/you/.npm/_cacache", displayTarget("/home/you/.npm/_cacache"))
	assert.Equal(t, "apt-get clean", displayTarget("apt-get clean"))
}

// Opt-in actions start unpicked in the picker and say so in the plan table.
func TestOptInActionsStartUnpicked(t *testing.T) {
	opt := confirm.Action{ID: "clean.packages.meta.linux-generic", Description: "Remove kernel metapackage linux-generic", OptIn: true}
	plain := confirm.Action{ID: "clean.packages", Description: "Remove packages"}
	assert.False(t, huhPrompter{}.preselected(opt))
	assert.True(t, huhPrompter{}.preselected(plain))
	assert.False(t, huhPrompter{startEmpty: true}.preselected(plain))

	r, buf := plainRenderer()
	renderPlan(r, confirm.Plan{Tool: "clean", Actions: []confirm.Action{plain, opt}})
	assert.Contains(t, buf.String(), "opt-in: pick it in the picker")
}
