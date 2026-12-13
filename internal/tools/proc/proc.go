// Package proc lists the processes using the most CPU or memory. CPU% is
// measured over a short sample, not averaged since each process started.
package proc

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/procfs"
)

// Defaults for Options.
const (
	DefaultTop    = 15
	DefaultSample = 500 * time.Millisecond
	SortCPU       = "cpu"
	SortMem       = "mem"
)

// maxCommand caps a command line in the result, as ports does.
const maxCommand = 200

// Deps is how proc reaches the system; tests pass fakes.
type Deps struct {
	FS         platform.FS
	LookupUser func(uid int) string // nil: show the number
	PageSize   int                  // bytes per page, for RSS; 0 means 4096
	Self       int                  // tw's own PID, left out of the list; 0: none
	// Wait sleeps for the CPU sample. nil means a real sleep; tests use it
	// to change the fake /proc between the two readings.
	Wait func(ctx context.Context, d time.Duration) error
}

// Options select and order the processes.
type Options struct {
	Query  string        // fuzzy filter on name and command line
	Sort   string        // SortCPU (default) or SortMem
	Top    int           // rows to keep; 0 means DefaultTop
	All    bool          // keep every matching row (Top is ignored)
	Sample time.Duration // CPU sample length; 0 means DefaultSample
}

// Report is the result of `tw proc`.
type Report struct {
	Processes []Process `json:"processes"`
	Matched   int       `json:"matched"` // processes that matched the query, before Top
	Sort      string    `json:"sort"`
	SampleMS  int64     `json:"sample_ms"`
}

// Process is one row.
type Process struct {
	PID  int    `json:"pid"`
	PPID int    `json:"ppid"`
	User string `json:"user"`
	UID  int    `json:"uid"` // -1 when unknown
	Name string `json:"name"`
	// Command is the command line, cut at 200 characters; empty for kernel
	// threads, which have none.
	Command string `json:"command"`
	State   string `json:"state"` // R running, S sleeping, D disk wait, Z zombie, ...
	// CPUPercent is relative to one CPU over the sample: 200 means two CPUs
	// fully busy (the convention of top and docker stats).
	CPUPercent float64   `json:"cpu_percent"`
	RSSBytes   int64     `json:"rss_bytes"`
	MemPercent float64   `json:"mem_percent"`
	Started    time.Time `json:"started"`
}

// Run reads /proc twice, Sample apart, and returns the top processes.
func Run(ctx context.Context, d Deps, opts Options) (Report, error) {
	opts, err := opts.withDefaults()
	if err != nil {
		return Report{}, err
	}
	if d.PageSize <= 0 {
		d.PageSize = 4096
	}
	boot, err := procfs.BootTime(d.FS)
	if err != nil {
		return Report{}, fmt.Errorf("reading boot time: %w", err)
	}
	memTotal, err := procfs.MemTotal(d.FS)
	if err != nil {
		return Report{}, fmt.Errorf("reading memory size: %w", err)
	}

	first, err := snapshot(d, true)
	if err != nil {
		return Report{}, err
	}
	start := time.Now()
	if err := wait(ctx, d, opts.Sample); err != nil {
		return Report{}, err
	}
	second, err := snapshot(d, false)
	if err != nil {
		return Report{}, err
	}
	elapsed := time.Since(start)
	if d.Wait != nil {
		elapsed = opts.Sample // a fake wait takes no time; ticks are per Sample
	}

	rep := Report{Processes: []Process{}, Sort: opts.Sort, SampleMS: opts.Sample.Milliseconds()}
	type row struct {
		p     Process
		score int
	}
	var rows []row
	for _, p := range second {
		if p.PID == d.Self {
			continue
		}
		score := matchScore(opts.Query, p.Name, p.Command)
		if score == 0 {
			continue
		}
		// CPU used during the sample. A process that is new (not in the
		// first reading, or a reused PID) used all its ticks in it. For the
		// same process the counters only grow; if one went down anyway,
		// count nothing rather than its whole lifetime.
		used := p.CPUTicks()
		if before, ok := first[p.PID]; ok && before.StartTicks == p.StartTicks {
			used = 0 // the counters are unsigned: compare before subtracting
			if now, then := p.CPUTicks(), before.CPUTicks(); now > then {
				used = now - then
			}
		}
		cpu := float64(used) / procfs.TicksPerSecond / elapsed.Seconds() * 100
		rss := p.RSSPages * int64(d.PageSize)
		rows = append(rows, row{score: score, p: Process{
			PID: p.PID, PPID: p.PPID, UID: p.UID, User: userName(d, p.UID),
			Name: p.Name, Command: cut(p.Command), State: string(p.State),
			CPUPercent: round1(cpu), RSSBytes: rss, MemPercent: round1(float64(rss) / float64(memTotal) * 100),
			Started: procfs.StartTime(boot, p.StartTicks).UTC(),
		}})
	}

	// Best matches first, then the sort key, then PID for a stable order.
	slices.SortFunc(rows, func(a, b row) int {
		if a.score != b.score {
			return b.score - a.score
		}
		ka, kb := a.p.CPUPercent, b.p.CPUPercent
		if opts.Sort == SortMem {
			ka, kb = float64(a.p.RSSBytes), float64(b.p.RSSBytes)
		}
		switch {
		case ka > kb:
			return -1
		case ka < kb:
			return 1
		}
		return a.p.PID - b.p.PID
	})
	rep.Matched = len(rows)
	if !opts.All && len(rows) > opts.Top {
		rows = rows[:opts.Top]
	}
	for _, r := range rows {
		rep.Processes = append(rep.Processes, r.p)
	}
	return rep, nil
}

func (o Options) withDefaults() (Options, error) {
	switch o.Sort {
	case "":
		o.Sort = SortCPU
	case SortCPU, SortMem:
	default:
		return o, fmt.Errorf("sort must be %s or %s, not %q", SortCPU, SortMem, o.Sort)
	}
	if o.Top < 0 {
		return o, errors.New("top must be at least 1")
	}
	if o.Top == 0 {
		o.Top = DefaultTop
	}
	if o.Sample <= 0 {
		o.Sample = DefaultSample
	}
	return o, nil
}

// snapshot reads every process. Processes that end while we read are
// skipped: /proc changes under us all the time.
// snapshot reads every process. The first reading only needs the CPU
// counters and start times (statOnly); the second also names them.
func snapshot(d Deps, statOnly bool) (map[int]procfs.Proc, error) {
	pids, err := procfs.PIDs(d.FS)
	if err != nil {
		return nil, fmt.Errorf("listing processes: %w", err)
	}
	read := procfs.Read
	if statOnly {
		read = procfs.ReadStat
	}
	procs := make(map[int]procfs.Proc, len(pids))
	for _, pid := range pids {
		if p, err := read(d.FS, pid); err == nil {
			procs[pid] = p
		}
	}
	return procs, nil
}

func wait(ctx context.Context, d Deps, dur time.Duration) error {
	if d.Wait != nil {
		return d.Wait(ctx, dur)
	}
	t := time.NewTimer(dur)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// matchScore ranks how well query matches a process (higher is better,
// 0 is no match), case-insensitively:
//
//	4  the name is the query
//	3  the name contains it
//	2  the command line contains it
//	1  its letters appear in order in the name or command line ("ngx" → nginx)
func matchScore(query, name, command string) int {
	if query == "" {
		return 1
	}
	q, n, c := strings.ToLower(query), strings.ToLower(name), strings.ToLower(command)
	switch {
	case n == q:
		return 4
	case strings.Contains(n, q):
		return 3
	case strings.Contains(c, q):
		return 2
	case subsequence(q, n) || subsequence(q, c):
		return 1
	}
	return 0
}

// subsequence reports whether every rune of q appears in s, in order.
func subsequence(q, s string) bool {
	rest := []rune(q)
	for _, r := range s {
		if len(rest) > 0 && r == rest[0] {
			rest = rest[1:]
		}
	}
	return len(rest) == 0
}

func userName(d Deps, uid int) string {
	switch {
	case uid < 0:
		return "?"
	case d.LookupUser != nil:
		return d.LookupUser(uid)
	}
	return strconv.Itoa(uid)
}

func cut(s string) string { return procfs.CutCommand(s, maxCommand) }

func round1(f float64) float64 { return float64(int64(f*10+0.5)) / 10 }
