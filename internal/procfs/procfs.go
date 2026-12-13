// Package procfs reads process information from /proc, through platform.FS
// so tests can use a fake /proc tree. ports (socket owners, kill) and proc
// (the process list) share it.
package procfs

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/shariffcc/toolwright/internal/platform"
)

// TicksPerSecond is USER_HZ, the unit of the CPU times and start time in
// /proc/<pid>/stat. It is 100 on every Linux architecture tw builds for
// (amd64, arm64); the kernel keeps it fixed for userspace whatever its
// internal tick rate.
const TicksPerSecond = 100

// Proc is one process as /proc shows it.
type Proc struct {
	PID        int
	PPID       int
	Name       string // /proc/<pid>/comm (at most 15 characters)
	Command    string // /proc/<pid>/cmdline, arguments joined by spaces; "" for kernel threads
	State      byte   // R, S, D, Z, T, I, ...
	UTime      uint64 // CPU time in user mode, ticks
	STime      uint64 // CPU time in kernel mode, ticks
	StartTicks uint64 // start time, ticks since boot; also detects PID reuse
	RSSPages   int64  // resident set size, in pages
	UID        int    // real user ID; -1 when unknown
}

// CPUTicks is the total CPU time used so far.
func (p Proc) CPUTicks() uint64 { return p.UTime + p.STime }

// IsKernelThread reports whether p is a kernel thread (kthreadd, PID 2, or
// one of its children), which must never be signalled.
func (p Proc) IsKernelThread() bool { return p.PID == 2 || p.PPID == 2 }

// PIDs lists the numeric entries of /proc.
func PIDs(fsys platform.FS) ([]int, error) {
	entries, err := fsys.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	pids := make([]int, 0, len(entries))
	for _, e := range entries {
		if pid, err := strconv.Atoi(e.Name()); err == nil {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}

// Read reads one process. It fails only when /proc/<pid>/stat cannot be
// read (the process is gone); comm, cmdline and status are best effort.
func Read(fsys platform.FS, pid int) (Proc, error) {
	p, err := ReadStat(fsys, pid)
	if err != nil {
		return p, err
	}
	dir := path.Join("/proc", strconv.Itoa(pid))
	if comm, err := fsys.ReadFile(path.Join(dir, "comm")); err == nil {
		p.Name = strings.TrimSpace(string(comm))
	}
	if cmd, err := fsys.ReadFile(path.Join(dir, "cmdline")); err == nil {
		p.Command = strings.TrimSpace(strings.ReplaceAll(string(cmd), "\x00", " "))
	}
	if status, err := fsys.ReadFile(path.Join(dir, "status")); err == nil {
		p.UID = statusUID(status)
	}
	return p, nil
}

// ReadStat reads only /proc/<pid>/stat: the counters, PPID and start time,
// without the name, command line or owner. One file instead of four, for
// readings that only need the CPU counters.
func ReadStat(fsys platform.FS, pid int) (Proc, error) {
	p := Proc{PID: pid, UID: -1}
	stat, err := fsys.ReadFile(path.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return p, err
	}
	if err := parseStat(string(stat), &p); err != nil {
		return p, fmt.Errorf("/proc/%d/stat: %w", pid, err)
	}
	return p, nil
}

// CutCommand shortens a command line to at most max bytes plus "…",
// cutting on a character boundary so the result stays valid UTF-8.
func CutCommand(s string, max int) string {
	if len(s) <= max {
		return s
	}
	n := max
	for n > 0 && !utf8.RuneStart(s[n]) {
		n-- // s[n] continues a multi-byte character: cut before it
	}
	return s[:n] + "…"
}

// parseStat reads /proc/<pid>/stat: "1234 (name) S 1 ...". The name can
// contain spaces and parentheses, so the fields after it start at the last
// ")". Field numbers below are those of proc(5).
func parseStat(s string, p *Proc) error {
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return errors.New("no ')' after the name")
	}
	if open := strings.IndexByte(s, '('); open >= 0 && open < i {
		p.Name = s[open+1 : i]
	}
	// f[0] is field 3 (state). The kernel always writes all 52 fields;
	// shorter lines (hand-made test files) just leave the rest zero.
	f := strings.Fields(s[i+1:])
	field := func(n int) string { // n is the proc(5) field number
		if n-3 < len(f) {
			return f[n-3]
		}
		return ""
	}
	if st := field(3); st != "" {
		p.State = st[0]
	}
	p.PPID, _ = strconv.Atoi(field(4))
	p.UTime, _ = strconv.ParseUint(field(14), 10, 64)
	p.STime, _ = strconv.ParseUint(field(15), 10, 64)
	p.StartTicks, _ = strconv.ParseUint(field(22), 10, 64)
	p.RSSPages, _ = strconv.ParseInt(field(24), 10, 64)
	return nil
}

// statusUID returns the real UID from /proc/<pid>/status ("Uid: r e s f").
func statusUID(status []byte) int {
	sc := bufio.NewScanner(bytes.NewReader(status))
	for sc.Scan() {
		if rest, ok := strings.CutPrefix(sc.Text(), "Uid:"); ok {
			if f := strings.Fields(rest); len(f) > 0 {
				if uid, err := strconv.Atoi(f[0]); err == nil {
					return uid
				}
			}
		}
	}
	return -1
}

// BootTime reads the boot time from /proc/stat ("btime <unix seconds>").
func BootTime(fsys platform.FS) (time.Time, error) {
	data, err := fsys.ReadFile("/proc/stat")
	if err != nil {
		return time.Time{}, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if rest, ok := strings.CutPrefix(line, "btime "); ok {
			sec, err := strconv.ParseInt(strings.TrimSpace(rest), 10, 64)
			if err != nil {
				return time.Time{}, fmt.Errorf("/proc/stat btime: %w", err)
			}
			return time.Unix(sec, 0), nil
		}
	}
	return time.Time{}, errors.New("/proc/stat has no btime line")
}

// StartTime converts a start time in ticks since boot to wall-clock time.
func StartTime(boot time.Time, ticks uint64) time.Time {
	return boot.Add(time.Duration(ticks) * time.Second / TicksPerSecond) //nolint:gosec // ticks since boot fit
}

// MemTotal reads the total RAM in bytes from /proc/meminfo.
func MemTotal(fsys platform.FS) (int64, error) {
	data, err := fsys.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if rest, ok := strings.CutPrefix(line, "MemTotal:"); ok {
			f := strings.Fields(rest) // "16303384 kB"
			if len(f) > 0 {
				kb, err := strconv.ParseInt(f[0], 10, 64)
				if err != nil {
					return 0, fmt.Errorf("/proc/meminfo MemTotal: %w", err)
				}
				return kb * 1024, nil
			}
		}
	}
	return 0, errors.New("/proc/meminfo has no MemTotal line")
}
