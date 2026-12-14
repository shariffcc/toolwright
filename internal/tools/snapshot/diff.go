package snapshot

import (
	"fmt"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Ref names one side of a diff. File is "" for the machine's state now.
type Ref struct {
	File    string    `json:"file"`
	Name    string    `json:"name,omitempty"`
	TakenAt time.Time `json:"taken_at"`
	AsRoot  bool      `json:"as_root"`
}

// Item is one entry of a section, shown as a key and a value, e.g.
// "tcp 0.0.0.0:22" = "sshd" or "curl" = "7.88.1-10+deb12u5".
type Item struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// Change is an item whose key is on both sides with a different value.
type Change struct {
	Key  string `json:"key"`
	From string `json:"from"`
	To   string `json:"to"`
}

// SectionDiff is what changed in one section.
type SectionDiff struct {
	Section string `json:"section"`
	// Skipped is true when the section was not collected on one side (no
	// systemd, docker or dpkg then); it is not compared.
	Skipped bool     `json:"skipped,omitempty"`
	Added   []Item   `json:"added"`
	Removed []Item   `json:"removed"`
	Changed []Change `json:"changed"`
}

// Count is the number of differences in the section.
func (d SectionDiff) Count() int { return len(d.Added) + len(d.Removed) + len(d.Changed) }

// Diff compares two snapshots, section by section.
type Diff struct {
	From     Ref           `json:"from"`
	To       Ref           `json:"to"`
	Changes  int           `json:"changes"` // added + removed + changed, over all sections
	Sections []SectionDiff `json:"sections"`
	// RootMismatch: one side was taken as root and the other not, so some
	// differences (crontabs, process names) come from that alone.
	RootMismatch bool `json:"root_mismatch"`
}

// RefOf describes a snapshot for a diff; file is "" for "now".
func RefOf(s Snapshot, file string) Ref {
	return Ref{File: file, Name: s.Name, TakenAt: s.TakenAt, AsRoot: s.AsRoot}
}

// Compare diffs from against to and returns the diff plus warnings (a
// root mismatch, sections that could not be compared).
func Compare(from, to Snapshot, fromRef, toRef Ref) (Diff, []string) {
	d := Diff{From: fromRef, To: toRef, Sections: make([]SectionDiff, 0, len(Sections))}
	var warnings []string
	if from.AsRoot != to.AsRoot {
		d.RootMismatch = true
		warnings = append(warnings, "one side was taken as root and the other not: crontabs and "+
			"process names differ for that reason alone (take both with or both without sudo)")
	}
	for _, sec := range Sections {
		sd := SectionDiff{Section: sec, Added: []Item{}, Removed: []Item{}, Changed: []Change{}}
		if !from.Collected(sec) || !to.Collected(sec) {
			sd.Skipped = true
			warnings = append(warnings, sec+" not compared: not collected on both sides")
		} else {
			sd.Added, sd.Removed, sd.Changed = compareItems(Items(from, sec), Items(to, sec))
		}
		d.Changes += sd.Count()
		d.Sections = append(d.Sections, sd)
	}
	return d, warnings
}

// compareItems matches items by key.
func compareItems(from, to map[string]string) (added, removed []Item, changed []Change) {
	added, removed, changed = []Item{}, []Item{}, []Change{}
	for _, k := range slices.Sorted(maps.Keys(to)) {
		old, ok := from[k]
		switch {
		case !ok:
			added = append(added, Item{Key: k, Value: to[k]})
		case old != to[k]:
			changed = append(changed, Change{Key: k, From: old, To: to[k]})
		}
	}
	for _, k := range slices.Sorted(maps.Keys(from)) {
		if _, ok := to[k]; !ok {
			removed = append(removed, Item{Key: k, Value: from[k]})
		}
	}
	return added, removed, changed
}

// Items turns one section into key → value. The key is what identifies
// an item across snapshots; the value is what counts as a change.
func Items(s Snapshot, section string) map[string]string {
	m := map[string]string{}
	// add joins values that share a key (two processes on one port with
	// SO_REUSEPORT), sorted so the order never makes a change.
	add := func(k, v string) {
		if old, ok := m[k]; ok && old != v {
			parts := append(strings.Split(old, ", "), v)
			slices.Sort(parts)
			v = strings.Join(slices.Compact(parts), ", ")
		}
		m[k] = v
	}
	switch section {
	case SectionKernel:
		if s.Kernel != "" {
			add("kernel", s.Kernel)
		}
	case SectionPorts:
		for _, p := range s.Ports {
			proc := p.Process
			if proc == "" {
				proc = "?"
			}
			add(p.Proto+" "+net.JoinHostPort(p.Address, strconv.Itoa(p.Port)), proc)
		}
	case SectionPackages:
		for _, p := range s.Packages {
			add(p.Name, p.Version)
		}
	case SectionServices:
		for _, sv := range s.Services {
			add(sv.Name, orDash(sv.Enabled)+", "+sv.State)
		}
	case SectionJobs:
		for _, j := range s.Jobs {
			v := j.Schedule + ": " + j.Command
			if j.User != "" {
				v += " (" + j.User + ")"
			}
			add(j.Kind+" "+j.Source, v)
		}
	case SectionContainers:
		for _, c := range s.Containers {
			add(c.Name, c.Image+", "+c.State)
		}
	case SectionMounts:
		for _, mt := range s.Mounts {
			add(mt.Path, mt.Device+" ("+mt.FSType+")")
		}
	case SectionUsers:
		for _, u := range s.Users {
			add(u.Name, fmt.Sprintf("uid %d, %s, %s", u.UID, u.Home, u.Shell))
		}
	}
	return m
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
