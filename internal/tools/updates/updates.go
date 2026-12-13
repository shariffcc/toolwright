// Package updates reports pending package updates without touching the
// network: it reads what apt already knows.
package updates

import (
	"bufio"
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/shariffcc/toolwright/internal/platform"
)

// StaleAfter is how old apt's package lists may get before tw suggests
// `sudo apt update`.
const StaleAfter = 24 * time.Hour

// Files apt and Ubuntu's update-notifier keep.
const (
	listsPartial   = "/var/lib/apt/lists/partial"                 // touched by every apt update
	updateStamp    = "/var/lib/apt/periodic/update-success-stamp" // apt-daily's successful updates
	rebootRequired = "/run/reboot-required"
	rebootPkgs     = "/run/reboot-required.pkgs"
	osRelease      = "/proc/sys/kernel/osrelease"
	bootDir        = "/boot"
)

// Package is one pending upgrade (or a new package an upgrade pulls in).
type Package struct {
	Name     string   `json:"name"`
	Current  string   `json:"current,omitempty"` // absent: newly installed
	Version  string   `json:"version"`
	Arch     string   `json:"arch"`
	Origins  []string `json:"origins"` // e.g. "Ubuntu:24.04/noble-security"
	Security bool     `json:"security"`
}

// Report is the result of `tw updates`.
type Report struct {
	Available      bool      `json:"available"`              // false without apt
	ListsUpdated   time.Time `json:"lists_updated,omitzero"` // last apt update; absent if never
	ListsStale     bool      `json:"lists_stale"`            // older than a day, or never updated
	Upgrades       []Package `json:"upgrades"`               // what `apt-get dist-upgrade` would install
	Security       int       `json:"security"`               // upgrades from a -security suite
	Phased         []string  `json:"phased"`                 // Ubuntu: held back by phasing
	Removals       []string  `json:"removals"`               // packages the upgrade would remove
	Held           []string  `json:"held"`                   // apt-mark hold
	RebootRequired bool      `json:"reboot_required"`        // /run/reboot-required exists
	RebootPackages []string  `json:"reboot_packages"`        // from /run/reboot-required.pkgs
	RunningKernel  string    `json:"running_kernel,omitempty"`
	NewestKernel   string    `json:"newest_kernel,omitempty"` // newest in /boot, when newer than running
}

// NeedsAttention is true when tw updates should exit 3: security updates
// are pending or the system asks for a reboot.
func (r Report) NeedsAttention() bool { return r.Security > 0 || r.RebootRequired }

// Deps is how the tool reaches the system.
type Deps struct {
	FS     platform.FS
	Runner platform.Runner
	Now    time.Time
}

// Run collects the report. Without apt it returns a warning and an
// unavailable report.
func Run(ctx context.Context, d Deps) (Report, []string, error) {
	rep := Report{Upgrades: []Package{}, Phased: []string{}, Removals: []string{}, Held: []string{}, RebootPackages: []string{}}
	if _, err := d.Runner.LookPath("apt-get"); err != nil {
		return rep, []string{"updates skipped: apt-get is not installed (not a Debian or Ubuntu system?)"}, nil
	}
	rep.Available = true
	var warnings []string

	rep.ListsUpdated = listsUpdated(d.FS)
	switch age := d.Now.Sub(rep.ListsUpdated); {
	case rep.ListsUpdated.IsZero():
		rep.ListsStale = true
		warnings = append(warnings, "apt's package lists have never been updated: run `sudo apt update` for current results")
	case age > StaleAfter:
		rep.ListsStale = true
		warnings = append(warnings, fmt.Sprintf("apt's package lists are %d days old: run `sudo apt update` for current results",
			int(age/(24*time.Hour))))
	}

	// -s simulates: no root, no lock, no network. LC_ALL=C keeps the
	// headings parseable.
	out, err := d.Runner.Output(ctx, platform.Cmd{Name: "apt-get", Args: []string{"-s", "dist-upgrade"}, Env: []string{"LC_ALL=C"}})
	if err != nil {
		return rep, warnings, fmt.Errorf("simulating the upgrade: %w", err)
	}
	sim := ParseSimulation(string(out))
	rep.Upgrades, rep.Phased, rep.Removals = sim.Upgrades, sim.Phased, sim.Removals
	for _, p := range rep.Upgrades {
		if p.Security {
			rep.Security++
		}
	}
	// Security updates first, then by name: apt's own order means nothing.
	slices.SortStableFunc(rep.Upgrades, func(a, b Package) int {
		if a.Security != b.Security {
			if a.Security {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})

	held, err := d.Runner.Output(ctx, platform.Cmd{Name: "apt-mark", Args: []string{"showhold"}, Env: []string{"LC_ALL=C"}})
	if err != nil {
		warnings = append(warnings, "held packages unknown: "+err.Error())
	} else {
		rep.Held = append(rep.Held, strings.Fields(string(held))...)
	}

	if _, err := d.FS.Stat(rebootRequired); err == nil {
		rep.RebootRequired = true
		if data, err := d.FS.ReadFile(rebootPkgs); err == nil {
			rep.RebootPackages = uniqueLines(string(data))
		}
	}
	warnings = append(warnings, kernelCheck(d.FS, &rep)...)
	return rep, warnings, nil
}

// listsUpdated is when apt last updated its lists successfully. apt-daily
// writes update-success-stamp only after an update that worked; a failed
// `apt update` (offline, a broken mirror) still touches lists/partial, so
// that is only the fallback, for systems without the stamp. The list
// files' own mtimes are the servers' Last-Modified times: never used.
func listsUpdated(fsys platform.FS) time.Time {
	for _, name := range []string{updateStamp, listsPartial} {
		if info, err := fsys.Stat(name); err == nil {
			return info.ModTime()
		}
	}
	return time.Time{}
}

// Simulation is what `apt-get -s dist-upgrade` says it would do.
type Simulation struct {
	Upgrades []Package
	Phased   []string
	Removals []string
}

// instLine matches "Inst <pkg> [<old>] (<new> <origin>, <origin>... [<arch>])";
// a newly installed package has no "[<old>]". What follows the closing
// parenthesis (dependency notes) is ignored.
var instLine = regexp.MustCompile(`^Inst (\S+)(?: \[([^\]]*)\])? \((\S+) (.*?) ?\[([^\]]+)\]\)`)

// ParseSimulation reads `apt-get -s dist-upgrade` output (LC_ALL=C).
func ParseSimulation(out string) Simulation {
	sim := Simulation{Upgrades: []Package{}, Phased: []string{}, Removals: []string{}}
	inPhased := false
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		line := sc.Text()
		if inPhased {
			if strings.HasPrefix(line, " ") {
				sim.Phased = append(sim.Phased, strings.Fields(line)...)
				continue
			}
			inPhased = false
		}
		switch {
		case strings.HasPrefix(line, "The following upgrades have been deferred due to phasing:"):
			inPhased = true
		case strings.HasPrefix(line, "Inst "):
			if m := instLine.FindStringSubmatch(line); m != nil {
				sim.Upgrades = append(sim.Upgrades, newPackage(m))
			}
		case strings.HasPrefix(line, "Remv "):
			if f := strings.Fields(line); len(f) > 1 {
				sim.Removals = append(sim.Removals, f[1])
			}
		}
	}
	return sim
}

func newPackage(m []string) Package {
	p := Package{Name: m[1], Current: m[2], Version: m[3], Arch: m[5], Origins: []string{}}
	for _, o := range strings.Split(m[4], ", ") {
		if o = strings.TrimSpace(o); o == "" {
			continue
		}
		p.Origins = append(p.Origins, o)
		// "<origin>:<release>/<suite>"; Debian 12's security suite is now
		// "oldstable-security", so the suffix is what counts.
		if _, suite, ok := strings.Cut(o, "/"); ok && strings.HasSuffix(suite, "-security") {
			p.Security = true
		}
	}
	return p
}

// kernelCheck compares the running kernel with the newest of the same
// flavour in /boot. Debian rarely writes /run/reboot-required, so this is
// how a pending kernel shows there; it is a warning, not exit 3.
func kernelCheck(fsys platform.FS, rep *Report) []string {
	data, err := fsys.ReadFile(osRelease)
	if err != nil {
		return nil
	}
	running := strings.TrimSpace(string(data))
	rep.RunningKernel = running
	entries, err := fsys.ReadDir(bootDir)
	if err != nil {
		return nil // containers have no /boot
	}
	newest := running
	for _, e := range entries {
		v, ok := strings.CutPrefix(e.Name(), "vmlinuz-")
		if !ok || flavour(v) != flavour(running) {
			continue
		}
		if CompareKernels(v, newest) > 0 {
			newest = v
		}
	}
	if newest == running {
		return nil
	}
	rep.NewestKernel = newest
	return []string{fmt.Sprintf("running kernel %s, but %s is installed: reboot to use it", running, newest)}
}

// flavour is what follows the version and its ABI number: "generic" in
// "6.8.0-45-generic", "cloud-amd64" in "6.1.0-28-cloud-amd64", "amd64" in
// "6.10.11+bpo-amd64" (backports have no ABI number). Only kernels of one
// flavour replace each other, so a cloud or rt kernel installed next to
// the running amd64 one is no reason to reboot.
func flavour(v string) string {
	_, rest, ok := strings.Cut(v, "-")
	if !ok {
		return ""
	}
	if abi, after, ok := strings.Cut(rest, "-"); ok && isNumber(abi) {
		return after
	}
	if isNumber(rest) {
		return "" // "6.1.0-28": no flavour
	}
	return rest
}

var numberOrText = regexp.MustCompile(`\d+|\D+`)

// CompareKernels compares kernel release strings part by part, numbers as
// numbers: "6.8.0-100-generic" is newer than "6.8.0-45-generic".
func CompareKernels(a, b string) int {
	pa, pb := numberOrText.FindAllString(a, -1), numberOrText.FindAllString(b, -1)
	for i := 0; i < len(pa) && i < len(pb); i++ {
		x, y := pa[i], pb[i]
		if isNumber(x) && isNumber(y) {
			x, y = strings.TrimLeft(x, "0"), strings.TrimLeft(y, "0")
			if len(x) != len(y) {
				return cmp.Compare(len(x), len(y))
			}
		}
		if c := strings.Compare(x, y); c != 0 {
			return c
		}
	}
	return cmp.Compare(len(pa), len(pb))
}

func isNumber(s string) bool { return s != "" && s[0] >= '0' && s[0] <= '9' }

// uniqueLines returns the non-empty lines of s, each once, in order.
func uniqueLines(s string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" && !seen[l] {
			seen[l] = true
			out = append(out, l)
		}
	}
	return out
}
