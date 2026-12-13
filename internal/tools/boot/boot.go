// Package boot explains a slow startup with systemd-analyze: the time of
// each boot phase, the slowest units and the critical chain to the default
// target. Read-only.
package boot

import (
	"context"
	"errors"
	"time"

	"github.com/shariffcc/toolwright/internal/systemd"
)

// DefaultTop is how many of the slowest units are shown.
const DefaultTop = 10

// Report is the result of `tw boot`. Times are whole milliseconds; a phase
// that does not apply (containers have no firmware, loader or kernel phase)
// is 0. Available is false when systemd is not running here: everything
// else is then empty and a warning says why.
type Report struct {
	Available   bool        `json:"available"`
	FirmwareMS  int64       `json:"firmware_ms"`
	LoaderMS    int64       `json:"loader_ms"`
	KernelMS    int64       `json:"kernel_ms"`
	InitrdMS    int64       `json:"initrd_ms"`
	UserspaceMS int64       `json:"userspace_ms"`
	TotalMS     int64       `json:"total_ms"`
	Target      string      `json:"target"`       // e.g. "graphical.target"
	TargetAtMS  int64       `json:"target_at_ms"` // when Target was reached, in userspace
	Slowest     []UnitTime  `json:"slowest"`      // slowest first, at most Options.Top
	Chain       []ChainLink `json:"critical_chain"`
}

// UnitTime is how long one unit took to start.
type UnitTime struct {
	Unit   string `json:"unit"`
	TookMS int64  `json:"took_ms"`
}

// ChainLink is one unit of the critical chain. Depth 0 is the target,
// 1 what it waited for, and so on.
type ChainLink struct {
	Unit   string `json:"unit"`
	Depth  int    `json:"depth"`
	AtMS   int64  `json:"at_ms"`   // when it became active, in userspace
	TookMS int64  `json:"took_ms"` // 0 when systemd does not show it
}

// Options tune Run.
type Options struct {
	Top int // slowest units to keep; 0 means DefaultTop
}

// Run asks systemd-analyze about the last boot. A machine without systemd,
// or a boot that has not finished yet, is a warning, not an error.
func Run(ctx context.Context, c systemd.Client, opts Options) (Report, []string, error) {
	if opts.Top <= 0 {
		opts.Top = DefaultTop
	}
	rep := Report{Slowest: []UnitTime{}, Chain: []ChainLink{}}

	bt, err := c.AnalyzeTime(ctx)
	if w, stop := skip(err); stop {
		return rep, w, nil
	} else if err != nil {
		return rep, nil, err
	}
	rep.Available = true
	rep.FirmwareMS, rep.LoaderMS, rep.KernelMS = ms(bt.Firmware), ms(bt.Loader), ms(bt.Kernel)
	rep.InitrdMS, rep.UserspaceMS, rep.TotalMS = ms(bt.Initrd), ms(bt.Userspace), ms(bt.Total)
	rep.Target, rep.TargetAtMS = bt.Target, ms(bt.TargetAt)

	blame, err := c.Blame(ctx)
	if err != nil {
		return rep, nil, err
	}
	for _, u := range blame[:min(opts.Top, len(blame))] {
		rep.Slowest = append(rep.Slowest, UnitTime{Unit: u.Unit, TookMS: ms(u.Took)})
	}

	chain, err := c.CriticalChain(ctx, "")
	if err != nil {
		return rep, nil, err
	}
	for _, l := range chain {
		rep.Chain = append(rep.Chain, ChainLink{Unit: l.Unit, Depth: l.Depth, AtMS: ms(l.At), TookMS: ms(l.Took)})
	}
	return rep, nil, nil
}

// skip turns the two expected failures into a warning: no systemd here, or
// a boot still in progress (systemd-analyze has no totals until it ends).
func skip(err error) ([]string, bool) {
	switch {
	case systemd.IsUnavailable(err):
		return []string{"boot times skipped: " + err.Error()}, true
	case errors.Is(err, systemd.ErrBootNotFinished):
		return []string{"boot has not finished yet (units are still starting): try again in a moment"}, true
	}
	return nil, false
}

// ms rounds to whole milliseconds.
func ms(d time.Duration) int64 { return d.Round(time.Millisecond).Milliseconds() }
