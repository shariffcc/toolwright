package systemd

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Unit is one line of `systemctl list-units`.
type Unit struct {
	Name        string `json:"name"`
	Load        string `json:"load"`   // loaded | not-found | masked ...
	Active      string `json:"active"` // active | inactive | failed | activating ...
	Sub         string `json:"sub"`    // running | dead | exited | failed ...
	Description string `json:"description"`
}

// UnitQuery filters ListUnits.
type UnitQuery struct {
	Type   string   // e.g. "service"; "" = every type
	States []string // e.g. {"failed"}; empty = systemctl's default
	All    bool     // include inactive units
}

// ListUnits runs `systemctl list-units --output=json`. JSON output works on
// every supported release (systemd 249, 252 and 255, checked in the v1.1
// fact checks), so there is no text parsing to break.
func (c Client) ListUnits(ctx context.Context, q UnitQuery) ([]Unit, error) {
	args := []string{"list-units", "--output=json"}
	if q.Type != "" {
		args = append(args, "--type="+q.Type)
	}
	if len(q.States) > 0 {
		args = append(args, "--state="+strings.Join(q.States, ","))
	}
	if q.All {
		args = append(args, "--all")
	}
	out, err := c.systemctl(ctx, args...)
	if err != nil {
		return nil, err
	}
	return ParseUnitsJSON(out)
}

// ParseUnitsJSON decodes `systemctl list-units --output=json`.
func ParseUnitsJSON(data []byte) ([]Unit, error) {
	// systemctl's own key names; decoded here, then copied into Unit so the
	// rest of tw has one naming style.
	var raw []struct {
		Unit        string `json:"unit"`
		Load        string `json:"load"`
		Active      string `json:"active"`
		Sub         string `json:"sub"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parsing systemctl list-units output: %w", err)
	}
	units := make([]Unit, 0, len(raw))
	for _, r := range raw {
		units = append(units, Unit{Name: r.Unit, Load: r.Load, Active: r.Active, Sub: r.Sub, Description: r.Description})
	}
	return units, nil
}

// Timer is one line of `systemctl list-timers`.
type Timer struct {
	Unit      string    `json:"unit"`
	Activates string    `json:"activates"`
	Next      time.Time `json:"next"` // zero: not scheduled
	Last      time.Time `json:"last"` // zero: never ran
}

// ListTimers runs `systemctl list-timers --all --output=json`.
func (c Client) ListTimers(ctx context.Context) ([]Timer, error) {
	out, err := c.systemctl(ctx, "list-timers", "--all", "--output=json")
	if err != nil {
		return nil, err
	}
	return ParseTimersJSON(out)
}

// ParseTimersJSON decodes `systemctl list-timers --output=json`. "next" and
// "last" are microseconds since the epoch, 0 meaning none. "left" and
// "passed" are ignored: in the captured output "left" repeats "next" instead
// of being a duration.
func ParseTimersJSON(data []byte) ([]Timer, error) {
	var raw []struct {
		Next      int64  `json:"next"`
		Last      int64  `json:"last"`
		Unit      string `json:"unit"`
		Activates string `json:"activates"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parsing systemctl list-timers output: %w", err)
	}
	timers := make([]Timer, 0, len(raw))
	for _, r := range raw {
		timers = append(timers, Timer{Unit: r.Unit, Activates: r.Activates, Next: fromMicros(r.Next), Last: fromMicros(r.Last)})
	}
	return timers, nil
}

func fromMicros(us int64) time.Time {
	if us <= 0 {
		return time.Time{}
	}
	return time.UnixMicro(us).UTC()
}

// Properties is the key=value output of `systemctl show`.
type Properties map[string]string

// Show runs `systemctl show <unit> -p ...`. A unit that does not exist makes
// systemctl print LoadState=not-found and still exit 0; Show turns that into
// ErrNotFound.
func (c Client) Show(ctx context.Context, unit string, props ...string) (Properties, error) {
	if !slices.Contains(props, "LoadState") {
		props = append(props, "LoadState")
	}
	// "--" ends the options: a unit name starting with "-" stays a name.
	out, err := c.systemctl(ctx, "show", "-p", strings.Join(props, ","), "--", unit)
	if err != nil {
		return nil, err
	}
	p := ParseShow(out)
	if p["LoadState"] == "not-found" {
		return p, fmt.Errorf("%w: %s", ErrNotFound, unit)
	}
	return p, nil
}

// ParseShow parses `systemctl show` output. systemctl prints properties in
// its own order, not the order asked for, so this returns a map.
//
// A property can appear more than once (a timer with two OnBootSec=-style
// triggers prints two TimersMonotonic= lines); the values are then joined
// with "\n", and Values splits them again.
func ParseShow(data []byte) Properties {
	p := Properties{}
	for _, line := range trimLines(string(data)) {
		if k, v, ok := strings.Cut(line, "="); ok {
			if old, seen := p[k]; seen {
				v = old + "\n" + v
			}
			p[k] = v
		}
	}
	return p
}

// Values returns every value of a property that can repeat; nil if unset.
func (p Properties) Values(key string) []string {
	v, ok := p[key]
	if !ok || v == "" {
		return nil
	}
	return strings.Split(v, "\n")
}

// ShowMany runs one `systemctl show -p ... -- <units...>` for many units,
// which is far faster than one call per unit. systemctl prints one block
// per unit, separated by a blank line, in the order the units were given
// (checked on systemd 249, 252 and 255); a unit that does not exist gets a
// block with LoadState=not-found. Id and LoadState are always asked for.
func (c Client) ShowMany(ctx context.Context, units []string, props ...string) ([]Properties, error) {
	if len(units) == 0 {
		return nil, nil
	}
	for _, want := range []string{"Id", "LoadState"} {
		if !slices.Contains(props, want) {
			props = append(props, want)
		}
	}
	args := append([]string{"show", "-p", strings.Join(props, ","), "--"}, units...)
	out, err := c.systemctl(ctx, args...)
	if err != nil {
		return nil, err
	}
	blocks := ParseShowMany(out)
	if len(blocks) != len(units) {
		// systemctl answers one block per unit it found; another count
		// means a name matched nothing (or, as a pattern, several).
		return nil, fmt.Errorf("%w: systemctl show returned %d unit(s) for %s", ErrNotFound, len(blocks), strings.Join(units, " "))
	}
	return blocks, nil
}

// ParseShowMany splits `systemctl show` output for several units into one
// Properties per blank-line-separated block.
func ParseShowMany(data []byte) []Properties {
	var out []Properties
	for _, block := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n\n") {
		if strings.TrimSpace(block) == "" {
			continue
		}
		out = append(out, ParseShow([]byte(block)))
	}
	return out
}

// Int returns a numeric property. "[not set]" (e.g. MemoryCurrent without
// memory accounting) and the "infinity" sentinel report ok=false.
func (p Properties) Int(name string) (int64, bool) {
	// "infinity" is printed as 18446744073709551615 (UINT64_MAX), which
	// overflows int64, so ParseInt rejects it along with "[not set]".
	n, err := strconv.ParseInt(p[name], 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

// Time parses a timestamp property such as "Sun 2026-12-13 08:42:42 UTC".
// systemctl prints the local zone's abbreviation; ParseInLocation with
// time.Local maps that abbreviation to the right offset. Empty or "n/a"
// means never (zero time).
func (p Properties) Time(name string) time.Time {
	v := p[name]
	if v == "" || v == "n/a" {
		return time.Time{}
	}
	t, err := time.ParseInLocation("Mon 2006-01-02 15:04:05 MST", v, time.Local)
	if err != nil {
		return time.Time{}
	}
	return t
}
