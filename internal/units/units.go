// Package units parses and formats human-friendly sizes ("100M", "1.5G") and
// durations ("30d", "2w"). The standard library's time.ParseDuration stops at
// hours, and has no size parser at all.
package units

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// Byte multiples. Toolwright uses binary (1024-based) units everywhere, like
// du and df do.
const (
	KiB int64 = 1 << (10 * (iota + 1)) // 1 << 10 = 1024
	MiB                                // 1 << 20
	GiB                                // 1 << 30
	TiB                                // 1 << 40
)

// ParseSize parses "512", "100K", "100M", "1.5G", "2T" (case-insensitive,
// optional trailing "B" or "iB": "100MB" and "100MiB" also work).
func ParseSize(s string) (int64, error) {
	orig := s
	s = strings.ToUpper(strings.TrimSpace(s))
	s = strings.TrimSuffix(strings.TrimSuffix(s, "IB"), "B")
	if s == "" {
		return 0, fmt.Errorf("invalid size %q", orig)
	}

	mult := int64(1)
	switch s[len(s)-1] {
	case 'K':
		mult = KiB
	case 'M':
		mult = MiB
	case 'G':
		mult = GiB
	case 'T':
		mult = TiB
	}
	if mult != 1 {
		s = s[:len(s)-1]
	}

	n, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || n < 0 || math.IsInf(n, 0) || math.IsNaN(n) {
		return 0, fmt.Errorf("invalid size %q (examples: 500K, 100M, 1.5G)", orig)
	}
	return int64(n * float64(mult)), nil
}

// FormatSize renders bytes as "0 B", "980 B", "1.5 KiB", "3.2 GiB".
func FormatSize(b int64) string {
	if b < 0 {
		return "-" + FormatSize(-b)
	}
	if b < KiB {
		return fmt.Sprintf("%d B", b)
	}
	units := []string{"KiB", "MiB", "GiB", "TiB", "PiB"}
	v := float64(b) / float64(KiB)
	i := 0
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}

// Day and Week are durations longer than time.Hour, which the time package
// deliberately does not define (days vary with DST; for "older than 30 days"
// that precision is irrelevant).
const (
	Day  = 24 * time.Hour
	Week = 7 * Day
)

// ParseDuration accepts everything time.ParseDuration does ("90m", "1h30m")
// plus whole or fractional days and weeks: "30d", "2w", "1.5d".
func ParseDuration(s string) (time.Duration, error) {
	orig := s
	s = strings.TrimSpace(strings.ToLower(s))
	for suffix, unit := range map[string]time.Duration{"d": Day, "w": Week} {
		if num, ok := strings.CutSuffix(s, suffix); ok {
			n, err := strconv.ParseFloat(num, 64)
			if err != nil || n < 0 {
				return 0, fmt.Errorf("invalid duration %q (examples: 12h, 30d, 2w)", orig)
			}
			return time.Duration(n * float64(unit)), nil
		}
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("invalid duration %q (examples: 12h, 30d, 2w)", orig)
	}
	return d, nil
}

// FormatAge renders a duration compactly for tables: "45s", "12m", "5h",
// "3d", "6w", "4mo", "2y".
func FormatAge(d time.Duration) string {
	switch {
	case d < 0:
		return "0s"
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < Day:
		return fmt.Sprintf("%dh", int(d.Hours()))
	case d < 2*Week:
		return fmt.Sprintf("%dd", int(d/Day))
	case d < 60*Day:
		return fmt.Sprintf("%dw", int(d/Week))
	case d < 365*Day:
		return fmt.Sprintf("%dmo", int(d/(30*Day)))
	default:
		return fmt.Sprintf("%dy", int(d/(365*Day)))
	}
}
