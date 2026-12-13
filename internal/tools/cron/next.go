package cron

import (
	"time"
)

// maxCorrection: cron(8) treats clock changes of more than 3 hours as
// corrections, not daylight saving time.
const maxCorrection = 3 * time.Hour

// searchYears bounds the search for a matching day. Eight years always
// contain a 29 February, even across 2100 (not a leap year: 2096 and 2104
// are the leap years around it), so only impossible dates (30 February)
// give up.
const searchYears = 8

// Next returns the first time after `after` at which cron would run the
// job, in after's location (the system's local time for real crontabs).
// ok is false for @reboot and for schedules that never fire.
//
// Times are handled in two layers. A "civil" time is what a wall clock
// shows (2026-03-29 02:30), kept in a time.Time with location UTC so that
// adding a minute is plain arithmetic. An "instant" is a real moment. Most
// civil times are exactly one instant; around daylight saving time a civil
// time can be zero instants (skipped: spring forward) or two (repeated:
// fall back). cron's DST rules decide what happens then.
func (s Schedule) Next(after time.Time) (time.Time, bool) {
	if s.Reboot {
		return time.Time{}, false
	}
	loc := after.Location()
	after = after.Truncate(time.Second)

	// A civil time earlier than civil(after) can still be a later instant
	// when the UTC offset changes nearby (fall back), so start the search
	// that much earlier. Away from a transition the spread is 0.
	start := civil(after).Add(-offsetSpread(after, loc)).Truncate(time.Minute)
	limit := civil(after).AddDate(searchYears, 0, 0)

	var best time.Time
	for c := start; ; c = c.Add(time.Minute) {
		var ok bool
		if c, ok = s.nextCivil(c, limit); !ok {
			break
		}
		// Once a candidate is found, a later civil time can only be an
		// earlier instant within the offset spread around it.
		if !best.IsZero() && c.Sub(civil(best)) > offsetSpread(best, loc) {
			break
		}
		for _, inst := range s.instants(c, loc) {
			if inst.After(after) && (best.IsZero() || inst.Before(best)) {
				best = inst
			}
		}
	}
	return best, !best.IsZero()
}

// instants maps a matching civil time to the moments cron runs the job.
func (s Schedule) instants(c time.Time, loc *time.Location) []time.Time {
	insts := resolve(c, loc)
	switch len(insts) {
	case 1:
		return insts
	case 2: // repeated hour (fall back)
		if s.fixedTime() && insts[1].Sub(insts[0]) <= maxCorrection {
			return insts[:1] // fixed-time jobs are not re-run
		}
		return insts
	default: // skipped hour (spring forward)
		change, size := gapEnd(c, loc)
		if s.fixedTime() && size <= maxCorrection {
			return []time.Time{change} // run right after the change
		}
		return nil // wildcard jobs follow the wall clock: no such minute
	}
}

// nextCivil returns the first civil time >= c that matches every field.
func (s Schedule) nextCivil(c, limit time.Time) (time.Time, bool) {
	for !c.After(limit) {
		y, mo, d := c.Date()
		switch {
		case !s.month.has(int(mo)):
			c = time.Date(y, mo+1, 1, 0, 0, 0, 0, time.UTC)
		case !s.dayMatches(c):
			c = time.Date(y, mo, d+1, 0, 0, 0, 0, time.UTC)
		case !s.hour.has(c.Hour()):
			c = time.Date(y, mo, d, c.Hour()+1, 0, 0, 0, time.UTC)
		case !s.minute.has(c.Minute()):
			c = c.Add(time.Minute)
		default:
			return c, true
		}
	}
	return time.Time{}, false
}

// dayMatches applies the day-of-month / day-of-week rule.
func (s Schedule) dayMatches(c time.Time) bool {
	dom, dow := s.dom.has(c.Day()), s.dow.has(int(c.Weekday()))
	if s.dom.star || s.dow.star {
		return dom && dow
	}
	return dom || dow
}

// civil returns the wall-clock reading of t as a UTC time.
func civil(t time.Time) time.Time {
	y, mo, d := t.Date()
	return time.Date(y, mo, d, t.Hour(), t.Minute(), t.Second(), 0, time.UTC)
}

// offsetAt returns loc's UTC offset in seconds at unix time sec.
func offsetAt(sec int64, loc *time.Location) int {
	_, off := time.Unix(sec, 0).In(loc).Zone()
	return off
}

// offsetsNear returns the distinct UTC offsets loc uses within a day and a
// half of unix time sec: enough to see any transition that can affect it.
func offsetsNear(sec int64, loc *time.Location) []int {
	const span = 36 * 3600
	var offs []int
	for _, at := range []int64{sec - span, sec, sec + span} {
		off := offsetAt(at, loc)
		if len(offs) == 0 || offs[len(offs)-1] != off {
			offs = append(offs, off)
		}
	}
	return offs
}

// offsetSpread is the largest difference between UTC offsets near t.
func offsetSpread(t time.Time, loc *time.Location) time.Duration {
	offs := offsetsNear(t.Unix(), loc)
	lo, hi := offs[0], offs[0]
	for _, o := range offs {
		lo, hi = min(lo, o), max(hi, o)
	}
	return time.Duration(hi-lo) * time.Second
}

// resolve returns the instants (0, 1 or 2, ascending) whose wall clock in
// loc reads the civil time c. An offset o fits if the instant c-o really
// has offset o.
func resolve(c time.Time, loc *time.Location) []time.Time {
	sec := c.Unix() // the civil digits read as if they were UTC
	var out []time.Time
	for _, o := range offsetsNear(sec, loc) {
		inst := sec - int64(o)
		if offsetAt(inst, loc) == o {
			t := time.Unix(inst, 0).In(loc)
			if len(out) == 0 || !out[len(out)-1].Equal(t) {
				out = append(out, t)
			}
		}
	}
	if len(out) == 2 && out[1].Before(out[0]) {
		out[0], out[1] = out[1], out[0]
	}
	return out
}

// gapEnd finds, for a civil time c that was skipped, the instant the clock
// jumped and how far it jumped.
func gapEnd(c time.Time, loc *time.Location) (time.Time, time.Duration) {
	sec := c.Unix()
	offs := offsetsNear(sec, loc)
	lo, hi := offs[0], offs[0]
	for _, o := range offs {
		lo, hi = min(lo, o), max(hi, o)
	}
	// Between these two instants the offset changes from lo to hi.
	// Binary search for the first second with the new offset. (A search
	// over an int range: each step halves the interval.)
	a, b := sec-int64(hi), sec-int64(lo)
	before := offsetAt(a, loc)
	for a < b {
		mid := a + (b-a)/2
		if offsetAt(mid, loc) == before {
			a = mid + 1
		} else {
			b = mid
		}
	}
	return time.Unix(a, 0).In(loc), time.Duration(hi-lo) * time.Second
}
