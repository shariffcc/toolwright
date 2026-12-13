package clean

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/fsize"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/units"
)

// Action IDs of system items.
const (
	idAptCache   = "clean.apt-cache"
	idAutoremove = "clean.autoremove" // packages + kernels in one apt run
	idPackages   = "clean.packages"
	idKernels    = "clean.kernels"
	idJournal    = "clean.journal"
	snapIDPrefix = "clean.snaps."
)

// aptEnv keeps apt from asking questions, and LC_ALL=C keeps the output of
// every command we parse in English whatever the user's locale.
var (
	aptEnv = []string{"DEBIAN_FRONTEND=noninteractive", "LC_ALL=C"}
	cEnv   = []string{"LC_ALL=C"}
)

// --- apt cache -------------------------------------------------------------

func aptCleanCmd() platform.Cmd {
	return platform.Cmd{Name: "apt-get", Args: []string{"clean"}, Env: aptEnv}
}

// apt plans `apt-get clean`, sized by the downloaded .deb files it deletes.
func (b *builder) apt(_ context.Context) planned {
	if _, err := b.d.Runner.LookPath("apt-get"); err != nil {
		return skipped(CatApt, "apt-get not found")
	}
	archives := b.d.sysPath("/var/cache/apt/archives")
	debs, n1 := sumFiles(b.d.FS, archives, func(name string) bool { return strings.HasSuffix(name, ".deb") })
	partial, n2 := sumFiles(b.d.FS, filepath.Join(archives, "partial"), func(string) bool { return true })
	if n1+n2 == 0 {
		return newPlanned(CatApt, nil) // cache already empty
	}
	cmd := aptCleanCmd()
	return newPlanned(CatApt, []confirm.Action{b.system(confirm.Action{
		ID:          idAptCache,
		Kind:        confirm.KindExec,
		Target:      cmd.String(),
		Description: fmt.Sprintf("Clear the apt package cache (%d downloaded package files)", n1+n2),
		Bytes:       debs + partial,
	})})
}

// sumFiles adds up the regular files in dir (not recursive) that keep
// accepts. A missing or unreadable dir counts as empty.
func sumFiles(fsys platform.FS, dir string, keep func(name string) bool) (bytes int64, n int) {
	entries, err := fsys.ReadDir(dir)
	if err != nil {
		return 0, 0
	}
	for _, e := range entries {
		if !e.Type().IsRegular() || !keep(e.Name()) {
			continue
		}
		info, err := fsys.Lstat(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		bytes += fsize.Allocated(info)
		n++
	}
	return bytes, n
}

// --- packages and kernels (apt autoremove) ---------------------------------

// aptLists is what `apt-get -s autoremove` would remove, split into old
// kernels and everything else. Toolwright never picks packages itself: apt's
// rules (which protect the running and newest kernels) decide.
type aptLists struct {
	packages []string
	kernels  []string
}

// kernelVersion matches a three-part kernel version inside a package name:
// "6.8.0-40" (Ubuntu), "6.1.0-18" (Debian 12), "6.10.11+bpo" (backports),
// "6.12.38+deb13" (Debian 13). Metapackages carry at most a two-part
// release ("linux-generic-hwe-24.04") or none ("linux-image-amd64"), so
// they never match.
var kernelVersion = regexp.MustCompile(`(^|-)[0-9]+\.[0-9]+\.[0-9]+([-+]|$)`)

// isKernelPackage reports whether an apt package belongs to one installed
// kernel version: linux-image-*, linux-headers-*, linux-modules-*, but also
// linux-hwe-6.5-headers-*, linux-objects-nvidia-*, linux-tools-6.8.0-40...
// Any "linux-" package with a kernel version in its name counts, so
// --skip kernels can't remove kernel pieces by calling them "packages".
//
// Metapackages (linux-generic, linux-generic-hwe-24.04,
// linux-image-amd64...) are never kernels: they pull in future kernels, so
// selecting them as "old kernels" would stop kernel updates. Like
// linux-firmware and linux-libc-dev, they are ordinary packages.
func isKernelPackage(name string) bool {
	return strings.HasPrefix(name, "linux-") && kernelVersion.MatchString(name)
}

// readAptLists runs apt's simulation (read-only, works without root).
func readAptLists(ctx context.Context, r platform.Runner) (aptLists, error) {
	out, err := r.Output(ctx, platform.Cmd{Name: "apt-get", Args: []string{"-s", "autoremove"}, Env: aptEnv})
	if err != nil {
		return aptLists{}, err
	}
	return parseAptSimulation(string(out)), nil
}

// parseAptSimulation reads lines like "Remv linux-image-6.8.0-40-generic [6.8.0-40.40]".
func parseAptSimulation(out string) aptLists {
	var l aptLists
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || f[0] != "Remv" {
			continue
		}
		if isKernelPackage(f[1]) {
			l.kernels = append(l.kernels, f[1])
		} else {
			l.packages = append(l.packages, f[1])
		}
	}
	return l
}

// autoremoveAction is one apt removal: its action (without size) and the
// exact command to run.
type autoremoveAction struct {
	action confirm.Action
	cmd    platform.Cmd
}

// autoremoveActions turns apt's lists into actions for the selected
// categories. With both selected, one `apt-get -y autoremove` does it all;
// with one, `apt-get -y remove` gets exactly apt's list for that category.
// The executor calls this again on fresh lists to check nothing changed.
func autoremoveActions(l aptLists, cats []string) []autoremoveAction {
	pk, kn := slices.Contains(cats, CatPackages), slices.Contains(cats, CatKernels)
	remove := func(pkgs []string) platform.Cmd {
		// AutomaticRemove=false: a user's apt.conf may make `remove` also
		// autoremove everything else, kernels included.
		return platform.Cmd{Name: "apt-get", Args: append([]string{"-y", "-o", "APT::Get::AutomaticRemove=false", "remove"}, pkgs...), Env: aptEnv}
	}
	var out []autoremoveAction
	switch {
	case pk && kn:
		all := append(append([]string{}, l.packages...), l.kernels...)
		if len(all) == 0 {
			return nil
		}
		cmd := platform.Cmd{Name: "apt-get", Args: []string{"-y", "autoremove"}, Env: aptEnv}
		out = append(out, autoremoveAction{cmd: cmd, action: confirm.Action{
			ID: idAutoremove, Kind: confirm.KindExec, Target: cmd.String(),
			// The description lists every package: it is what the user
			// approves, and the executor refuses if apt's list changed.
			Description: fmt.Sprintf("Remove %d orphaned package(s) and %d old kernel package(s) chosen by apt: %s",
				len(l.packages), len(l.kernels), strings.Join(all, ", ")),
		}})
	case pk && len(l.packages) > 0:
		cmd := remove(l.packages)
		out = append(out, autoremoveAction{cmd: cmd, action: confirm.Action{
			ID: idPackages, Kind: confirm.KindExec, Target: cmd.String(),
			Description: fmt.Sprintf("Remove %d orphaned package(s) listed by apt autoremove: %s",
				len(l.packages), strings.Join(l.packages, ", ")),
		}})
	case kn && len(l.kernels) > 0:
		cmd := remove(l.kernels)
		out = append(out, autoremoveAction{cmd: cmd, action: confirm.Action{
			ID: idKernels, Kind: confirm.KindExec, Target: cmd.String(),
			Description: fmt.Sprintf("Remove %d old kernel package(s) chosen by apt: %s",
				len(l.kernels), strings.Join(l.kernels, ", ")),
		}})
	}
	return out
}

// verifyRemoval simulates cmd (apt-get -s with the same arguments, which is
// read-only) and refuses unless apt would remove exactly want. `apt-get
// remove` also removes packages that depend on the ones named; this catches
// that before anything happens.
func verifyRemoval(ctx context.Context, r platform.Runner, cmd platform.Cmd, want []string) error {
	sim := cmd
	sim.Args = append([]string{"-s"}, slices.DeleteFunc(slices.Clone(cmd.Args), func(a string) bool { return a == "-y" })...)
	out, err := r.Output(ctx, sim)
	if err != nil {
		return err
	}
	l := parseAptSimulation(string(out))
	got := append(append([]string{}, l.packages...), l.kernels...)
	slices.Sort(got)
	wantSorted := slices.Sorted(slices.Values(want))
	if !slices.Equal(got, wantSorted) {
		return fmt.Errorf("apt would remove %s, not only the previewed %s: refusing (run apt yourself)",
			strings.Join(got, ", "), strings.Join(wantSorted, ", "))
	}
	return nil
}

// autoremove plans the packages and kernels categories (whichever of them
// are selected) from one apt simulation.
func (b *builder) autoremove(ctx context.Context, cats []string) (pkgs, kerns planned) {
	if _, err := b.d.Runner.LookPath("apt-get"); err != nil {
		return skipped(CatPackages, "apt-get not found"), skipped(CatKernels, "apt-get not found")
	}
	l, err := readAptLists(ctx, b.d.Runner)
	if err != nil {
		why := "apt-get -s autoremove failed: " + err.Error()
		return skipped(CatPackages, why), skipped(CatKernels, why)
	}

	pkgBytes, pkgErr := b.installedSize(ctx, l.packages)
	kernBytes, kernErr := b.installedSize(ctx, l.kernels)

	var actions []confirm.Action
	for _, ar := range autoremoveActions(l, cats) {
		a := ar.action
		switch a.ID {
		case idAutoremove:
			a.Bytes = pkgBytes + kernBytes
		case idPackages:
			a.Bytes = pkgBytes
		case idKernels:
			a.Bytes = kernBytes
		}
		actions = append(actions, b.system(a))
	}

	// Each category reports its own share of the (possibly shared) action.
	pkgs = newPlanned(CatPackages, actions)
	pkgs.summary.Bytes = pkgBytes
	kerns = newPlanned(CatKernels, actions)
	kerns.summary.Bytes = kernBytes
	if len(l.packages) == 0 {
		pkgs.summary = CategorySummary{Name: CatPackages, ActionIDs: []string{}}
	}
	if len(l.kernels) == 0 {
		kerns.summary = CategorySummary{Name: CatKernels, ActionIDs: []string{}}
	}
	if pkgErr != nil || kernErr != nil {
		// On both, so it shows whichever category is selected (add dedups).
		pkgs.warning = "packages: dpkg-query could not size every package; sizes are estimates"
		kerns.warning = pkgs.warning
	}
	return pkgs, kerns
}

// installedSize sums dpkg's Installed-Size (KiB) for packages.
func (b *builder) installedSize(ctx context.Context, pkgs []string) (int64, error) {
	if len(pkgs) == 0 {
		return 0, nil
	}
	// dpkg-query expands the "\n" in the format itself. It exits 1 if any
	// package is unknown but still prints the others, so parse stdout anyway.
	args := append([]string{"-W", "-f", `${Installed-Size}\n`}, pkgs...)
	out, err := b.d.Runner.Output(ctx, platform.Cmd{Name: "dpkg-query", Args: args, Env: cEnv})
	var kib int64
	for _, f := range strings.Fields(string(out)) {
		if n, perr := strconv.ParseInt(f, 10, 64); perr == nil {
			kib += n
		}
	}
	return kib * units.KiB, err
}

// --- journal ---------------------------------------------------------------

// journalCmd is the vacuum command for keep.
func journalCmd(keep time.Duration) platform.Cmd {
	return platform.Cmd{Name: "journalctl", Args: []string{"--vacuum-time=" + journalSpan(keep)}, Env: cEnv}
}

// journalSpan formats a duration the way systemd expects ("7d", "12h", "90s").
func journalSpan(d time.Duration) string {
	switch {
	case d%units.Day == 0:
		return fmt.Sprintf("%dd", d/units.Day)
	case d%time.Hour == 0:
		return fmt.Sprintf("%dh", d/time.Hour)
	default:
		return fmt.Sprintf("%ds", int64(d.Seconds()))
	}
}

// journalUsage matches "Archived and active journals take up 1.5G in the file system."
var journalUsage = regexp.MustCompile(`take up ([0-9.]+[KMGT]?)`)

// journal plans a journald vacuum. Its size is the whole journal: an upper
// bound, since entries newer than keep stay.
func (b *builder) journal(ctx context.Context) planned {
	if _, err := b.d.Runner.LookPath("journalctl"); err != nil {
		return skipped(CatJournal, "journalctl not found")
	}
	out, err := b.d.Runner.Output(ctx, platform.Cmd{Name: "journalctl", Args: []string{"--disk-usage"}, Env: cEnv})
	if err != nil {
		return skipped(CatJournal, "journalctl --disk-usage failed: "+err.Error())
	}
	m := journalUsage.FindStringSubmatch(string(out))
	if m == nil {
		return skipped(CatJournal, "could not read journal size")
	}
	size, err := units.ParseSize(m[1])
	if err != nil {
		return skipped(CatJournal, "could not read journal size")
	}
	cmd := journalCmd(b.o.JournalKeep)
	return newPlanned(CatJournal, []confirm.Action{b.system(confirm.Action{
		ID:     idJournal,
		Kind:   confirm.KindExec,
		Target: cmd.String(),
		Description: fmt.Sprintf("Delete journal logs older than %s (frees up to the size shown)",
			journalSpan(b.o.JournalKeep)),
		Bytes: size,
	})})
}

// --- snaps -----------------------------------------------------------------

// snapRev is a disabled (superseded) snap revision kept by snapd.
type snapRev struct{ name, rev string }

func (s snapRev) id() string { return snapIDPrefix + confirm.ID(s.name, "rev-"+s.rev) }

func (s snapRev) cmd() platform.Cmd {
	return platform.Cmd{Name: "snap", Args: []string{"remove", s.name, "--revision=" + s.rev}, Env: cEnv}
}

// readDisabledSnaps parses `snap list --all`:
//
//	Name    Version   Rev    Tracking       Publisher   Notes
//	core20  20240416  2318   latest/stable  canonical✓  base,disabled
func readDisabledSnaps(ctx context.Context, r platform.Runner) ([]snapRev, error) {
	out, err := r.Output(ctx, platform.Cmd{Name: "snap", Args: []string{"list", "--all"}, Env: cEnv})
	if err != nil {
		return nil, err
	}
	var revs []snapRev
	for i, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if i == 0 || len(f) < 4 { // header or blank
			continue
		}
		notes := strings.Split(f[len(f)-1], ",")
		if slices.Contains(notes, "disabled") {
			revs = append(revs, snapRev{name: f[0], rev: f[2]})
		}
	}
	return revs, nil
}

// snaps plans removal of disabled snap revisions.
func (b *builder) snaps(ctx context.Context) planned {
	if _, err := b.d.Runner.LookPath("snap"); err != nil {
		return skipped(CatSnaps, "snap not found")
	}
	revs, err := readDisabledSnaps(ctx, b.d.Runner)
	if err != nil {
		return skipped(CatSnaps, "snap list failed: "+err.Error())
	}
	var actions []confirm.Action
	for _, s := range revs {
		var size int64 // stays 0 (unknown) if the file can't be read
		file := b.d.sysPath(fmt.Sprintf("/var/lib/snapd/snaps/%s_%s.snap", s.name, s.rev))
		if info, err := b.d.FS.Lstat(file); err == nil {
			size = fsize.Allocated(info)
		}
		cmd := s.cmd()
		actions = append(actions, b.system(confirm.Action{
			ID:          s.id(),
			Kind:        confirm.KindExec,
			Target:      cmd.String(),
			Description: fmt.Sprintf("Remove disabled snap revision %s (rev %s)", s.name, s.rev),
			Bytes:       size,
		}))
	}
	return newPlanned(CatSnaps, actions)
}
