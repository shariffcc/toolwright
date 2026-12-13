package systemd

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/shariffcc/toolwright/internal/platform"
)

// ErrBootNotFinished is returned by systemd-analyze while units are still
// starting ("Bootup is not yet finished").
var ErrBootNotFinished = errors.New("boot has not finished yet")

// BootTimes are the phases of `systemd-analyze time`. A phase that does not
// apply (containers have no firmware, loader or kernel phase) is zero.
type BootTimes struct {
	Firmware  time.Duration
	Loader    time.Duration
	Kernel    time.Duration
	Initrd    time.Duration
	Userspace time.Duration
	Total     time.Duration
	Target    string        // e.g. "graphical.target"
	TargetAt  time.Duration // when Target was reached, counted in userspace
}

// AnalyzeTime runs `systemd-analyze time`.
func (c Client) AnalyzeTime(ctx context.Context) (BootTimes, error) {
	out, err := c.run(ctx, "systemd-analyze", "time")
	if err != nil {
		return BootTimes{}, bootErr(err)
	}
	return ParseAnalyzeTime(string(out))
}

// bootErr recognizes "Bootup is not yet finished" on stderr.
func bootErr(err error) error {
	var ce *platform.CmdError
	if errors.As(err, &ce) && strings.Contains(ce.Stderr, "not yet finished") {
		return ErrBootNotFinished
	}
	return err
}

// ParseAnalyzeTime parses output such as
//
//	Startup finished in 3.1s (firmware) + 1.2s (loader) + 2.5s (kernel) + 9.8s (userspace) = 16.6s
//	graphical.target reached after 9.7s in userspace.
//
// or, in a container, "Startup finished in 278ms (userspace)".
func ParseAnalyzeTime(out string) (BootTimes, error) {
	var bt BootTimes
	found := false
	for _, line := range trimLines(out) {
		line = strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(line, "Startup finished in "); ok {
			found = true
			phases, total, hasTotal := strings.Cut(rest, " = ")
			for _, part := range strings.Split(phases, " + ") {
				// part looks like "1.2s (loader)".
				value, name, ok := strings.Cut(strings.TrimSpace(part), " (")
				if !ok {
					continue
				}
				d, err := ParseDuration(value)
				if err != nil {
					return bt, fmt.Errorf("parsing systemd-analyze time: %w", err)
				}
				switch strings.TrimSuffix(name, ")") {
				case "firmware":
					bt.Firmware = d
				case "loader":
					bt.Loader = d
				case "kernel":
					bt.Kernel = d
				case "initrd":
					bt.Initrd = d
				case "userspace":
					bt.Userspace = d
				}
				bt.Total += d
			}
			if hasTotal {
				if d, err := ParseDuration(total); err == nil {
					bt.Total = d
				}
			}
			continue
		}
		// "graphical.target reached after 262ms in userspace." (the period
		// is missing on systemd 249).
		if target, rest, ok := strings.Cut(line, " reached after "); ok {
			value, _, _ := strings.Cut(rest, " in userspace")
			if d, err := ParseDuration(value); err == nil {
				bt.Target, bt.TargetAt = target, d
			}
		}
	}
	if !found {
		return bt, fmt.Errorf("parsing systemd-analyze time: no \"Startup finished\" line in %q", out)
	}
	return bt, nil
}

// UnitTime is one line of `systemd-analyze blame`.
type UnitTime struct {
	Unit string
	Took time.Duration
}

// Blame runs `systemd-analyze blame`, slowest first.
func (c Client) Blame(ctx context.Context) ([]UnitTime, error) {
	out, err := c.run(ctx, "systemd-analyze", "blame", "--no-pager")
	if err != nil {
		return nil, bootErr(err)
	}
	return ParseBlame(string(out))
}

// ParseBlame parses lines like "1min 2.345s foo.service" or " 84ms bar.service".
func ParseBlame(out string) ([]UnitTime, error) {
	var list []UnitTime
	for _, line := range trimLines(out) {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		unit := fields[len(fields)-1]
		d, err := ParseDuration(strings.Join(fields[:len(fields)-1], " "))
		if err != nil {
			return nil, fmt.Errorf("parsing systemd-analyze blame line %q: %w", line, err)
		}
		list = append(list, UnitTime{Unit: unit, Took: d})
	}
	return list, nil
}

// ChainLink is one unit in `systemd-analyze critical-chain`.
type ChainLink struct {
	Unit  string
	Depth int           // 0 for the target, 1 for what it waited on, ...
	At    time.Duration // when it became active, after userspace started
	Took  time.Duration // how long it took to start (0 if not shown)
}

// CriticalChain runs `systemd-analyze critical-chain [target]`.
func (c Client) CriticalChain(ctx context.Context, target string) ([]ChainLink, error) {
	args := []string{"critical-chain", "--no-pager"}
	if target != "" {
		args = append(args, "--", target) // a name starting with "-" stays a name
	}
	out, err := c.run(ctx, "systemd-analyze", args...)
	if err != nil {
		return nil, bootErr(err)
	}
	return ParseCriticalChain(string(out))
}

// treeBranches are the markers systemd draws before a child unit: ASCII in
// the C locale (which tw runs systemd with), box drawing in UTF-8 locales.
var treeBranches = []string{"`-", "|-", "\u2514\u2500", "\u251c\u2500"} // `- |- └─ ├─

// cutBranch finds the tree marker in line. Everything before it must be
// indentation (spaces, or the "|"/"│" of an enclosing branch); it returns
// the width of that indentation in runes and the text after the marker.
func cutBranch(line string) (indent int, rest string, ok bool) {
	for _, m := range treeBranches {
		i := strings.Index(line, m)
		if i < 0 || strings.Trim(line[:i], " |\u2502") != "" {
			continue
		}
		// Runes, not bytes: "│" is three bytes but one column.
		return utf8.RuneCountInString(line[:i]), line[i+len(m):], true
	}
	return 0, line, false
}

// ParseCriticalChain parses the tree printed by critical-chain. In the C
// locale (what tw runs):
//
//	graphical.target @262ms
//	`-multi-user.target @262ms
//	  `-systemd-logind.service @234ms +27ms
//
// and in a UTF-8 locale the same with "└─" (or "├─") as the branch.
func ParseCriticalChain(out string) ([]ChainLink, error) {
	var chain []ChainLink
	for _, line := range trimLines(out) {
		if strings.HasPrefix(line, "The time ") {
			continue // the two explanation lines at the top
		}
		// Depth is the indentation before the tree branch, two columns
		// per level; a line without a branch is the root (depth 0).
		body, depth := strings.TrimLeft(line, " "), 0
		if indent, rest, ok := cutBranch(line); ok {
			body, depth = rest, indent/2+1
		}
		fields := strings.Fields(body)
		if len(fields) == 0 {
			continue
		}
		link := ChainLink{Unit: fields[0], Depth: depth}
		// A time can be several fields ("@1min 2.345s +1min 30.5s"): each
		// runs from its "@" or "+" up to the next one.
		for i := 1; i < len(fields); {
			mark := fields[i][0]
			if mark != '@' && mark != '+' {
				i++
				continue
			}
			parts := []string{fields[i][1:]}
			for i++; i < len(fields) && fields[i][0] != '@' && fields[i][0] != '+'; i++ {
				parts = append(parts, fields[i])
			}
			d, err := ParseDuration(strings.Join(parts, " "))
			if err != nil {
				return nil, fmt.Errorf("parsing critical-chain line %q: %w", line, err)
			}
			if mark == '@' {
				link.At = d
			} else {
				link.Took = d
			}
		}
		chain = append(chain, link)
	}
	return chain, nil
}

// durationUnits are systemd's time-span suffixes (format_timespan), longest
// first so "min" is tried before "m" and "ms" before "s".
var durationUnits = []struct {
	suffix string
	d      time.Duration
}{
	{"month", 30*24*time.Hour + 10*time.Hour + 30*time.Minute}, // systemd's average month
	{"min", time.Minute},
	{"ms", time.Millisecond},
	{"us", time.Microsecond},              // systemd in the C locale, which tw uses
	{"\u00b5s", time.Microsecond},         // µ MICRO SIGN, what systemd prints in UTF-8 locales
	{"\u03bcs", time.Microsecond},         // μ GREEK SMALL LETTER MU, its look-alike
	{"y", 365*24*time.Hour + 6*time.Hour}, // systemd's average year
	{"w", 7 * 24 * time.Hour},
	{"d", 24 * time.Hour},
	{"h", time.Hour},
	{"s", time.Second},
}

// ParseDuration parses a systemd time span such as "1min 2.345s", "84ms" or
// "1h 5min". A value without a unit counts as seconds.
func ParseDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, errors.New("empty duration")
	}
	var total time.Duration
	for _, tok := range strings.Fields(s) {
		num, unit := tok, time.Second
		for _, u := range durationUnits {
			if n, ok := strings.CutSuffix(tok, u.suffix); ok && n != "" {
				num, unit = n, u.d
				break
			}
		}
		f, err := strconv.ParseFloat(num, 64)
		if err != nil || f < 0 {
			return 0, fmt.Errorf("invalid duration %q", s)
		}
		total += time.Duration(f * float64(unit))
	}
	return total, nil
}
