package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/systemd"
	"github.com/shariffcc/toolwright/internal/tools/ports"
	"github.com/shariffcc/toolwright/internal/tools/snapshot"
	"github.com/shariffcc/toolwright/internal/units"
)

// snapshotNow is the clock for new snapshots; tests replace it.
var snapshotNow = time.Now

func newSnapshotCmd(a *app) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "snapshot [name]",
		Short: "Save the machine's state now, compare it later",
		Long: "Save listening ports, installed packages, systemd services, cron jobs and\n" +
			"timers, docker containers, mounts, the kernel and users with a login shell\n" +
			"to ~/.local/state/toolwright/snapshots/<time>[-name].json (mode 0600, never\n" +
			"overwritten). Compare two snapshots, or one with now, with tw snapshot diff.\n" +
			"No environment values and no file contents are stored.",
		Example: "  tw snapshot before-upgrade\n  tw snapshot list\n  tw snapshot diff before-upgrade\n" +
			"  tw snapshot diff --check\n  tw snapshot rm before-upgrade",
		Args: usageArgs(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := ""
			if len(args) == 1 {
				name = args[0]
			}
			return a.snapshotSave(cmd.Context(), name)
		},
	}
	cmd.AddCommand(newSnapshotListCmd(a), newSnapshotDiffCmd(a), newSnapshotRmCmd(a))
	return cmd
}

func newSnapshotListCmd(a *app) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List saved snapshots, oldest first",
		Args:  usageArgs(cobra.NoArgs),
		RunE: func(*cobra.Command, []string) error {
			res, warnings, err := a.snapshotList()
			if err != nil {
				return err
			}
			return a.emit(result{Data: res, Warnings: warnings, Human: func(r *output.Renderer) { renderSnapshotList(r, res, time.Local) }})
		},
	}
}

func newSnapshotDiffCmd(a *app) *cobra.Command {
	var check bool
	cmd := &cobra.Command{
		Use:   "diff [A] [B]",
		Short: "What changed between two snapshots, or since one (default: the latest vs now)",
		Long: "Show what was added, removed or changed in each section. Without\n" +
			"arguments: the latest snapshot vs the machine now; with A: A vs now; with\n" +
			"A and B: A vs B. A snapshot is named by its file name, its name (the latest\n" +
			"one with that name), or a unique prefix of its file name.\n" +
			"--check exits 3 when anything changed.",
		Args: usageArgs(cobra.MaximumNArgs(2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			d, warnings, err := a.snapshotDiff(cmd.Context(), args)
			if err != nil {
				return err
			}
			var checkErr error
			if check && d.Changes > 0 {
				checkErr = apperr.New(apperr.CodeCheckFailed, "%d change(s) since %s", d.Changes, d.From.File)
			}
			return a.emit(result{Data: d, Warnings: warnings, Err: checkErr, Human: func(r *output.Renderer) { renderSnapshotDiff(r, d) }})
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "exit 3 if anything changed")
	return cmd
}

func newSnapshotRmCmd(a *app) *cobra.Command {
	return &cobra.Command{
		Use:   "rm <name>",
		Short: "Delete a saved snapshot (asks first)",
		Long: "Delete one snapshot, named by its file name, its name or a unique prefix.\n" +
			"A name shared by several snapshots must be given as the file name.",
		Args: usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.snapshotRm(cmd.Context(), args[0])
		},
	}
}

// ---------------------------------------------------------------------------
// save

// snapshotSaveResult is `data` for `tw snapshot [name]`.
type snapshotSaveResult struct {
	File    string         `json:"file"`
	Path    string         `json:"path"`
	Name    string         `json:"name,omitempty"`
	TakenAt time.Time      `json:"taken_at"`
	AsRoot  bool           `json:"as_root"`
	Counts  map[string]int `json:"counts"` // items per section
	Skipped []string       `json:"skipped"`
	DryRun  bool           `json:"dry_run"`
}

// snapshotDir is where snapshots live, under the (sudo) user's state dir.
func (a *app) snapshotDir() (string, error) {
	if a.idErr != nil {
		return "", a.idErr
	}
	return snapshot.Dir(a.id.StateDir(a.getenv)), nil
}

func (a *app) snapshotSave(ctx context.Context, name string) error {
	if name != "" {
		if err := snapshot.ValidName(name); err != nil {
			return apperr.Usage("%s", err.Error())
		}
	}
	dir, err := a.snapshotDir()
	if err != nil {
		return err
	}
	stop := a.out.Spinner("collecting the machine's state")
	snap, warnings := a.snapshotCollect(ctx)
	stop()
	snap.Name = name
	snap.Normalize()

	res := snapshotSaveResult{
		Name: name, TakenAt: snap.TakenAt, AsRoot: snap.AsRoot, Counts: snapshotCounts(snap),
		Skipped: snap.Skipped, DryRun: a.flags.DryRun,
		File: snapshot.FileName(snap.TakenAt, name),
	}
	res.Path = filepath.Join(dir, res.File)
	if !a.flags.DryRun {
		path, err := a.snapshotWrite(dir, snap)
		if err != nil {
			return err
		}
		res.Path, res.File = path, filepath.Base(path)
	}
	return a.emit(result{Data: res, Warnings: warnings, Human: func(r *output.Renderer) { renderSnapshotSaved(r, res) }})
}

// snapshotWrite saves snap with CreateExclusive (never replacing a file).
// Two snapshots in the same second would get the same file name: the next
// free second is used for the name then (taken_at inside stays exact).
func (a *app) snapshotWrite(dir string, snap snapshot.Snapshot) (string, error) {
	data, err := snapshot.Encode(snap)
	if err != nil {
		return "", err
	}
	created, err := a.snapshotMkdir(dir)
	// Even after an error, what was created goes to the sudo user.
	a.snapshotChown(created...)
	if err != nil {
		return "", snapshotFSErr(err, "creating "+dir)
	}
	for i := range 10 {
		path := filepath.Join(dir, snapshot.FileName(snap.TakenAt.Add(time.Duration(i)*time.Second), snap.Name))
		err := a.fs.CreateExclusive(path, data, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", snapshotFSErr(err, "writing "+path)
		}
		a.snapshotChown(path)
		return path, nil
	}
	return "", apperr.New(apperr.CodeInternal, "could not find a free file name in %s", dir)
}

// snapshotMkdir creates dir and its missing parents one level at a time
// (mode 0700) and returns the folders it created, top first. On a fresh
// account that can be ~/.local, ~/.local/state, toolwright/ and
// snapshots/: under sudo every one of them must go to the user, or the
// user's own programs could no longer write to ~/.local.
func (a *app) snapshotMkdir(dir string) ([]string, error) {
	var missing []string
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := a.fs.Lstat(d); !errors.Is(err, fs.ErrNotExist) {
			break // exists (or cannot be checked: MkdirAll will say why)
		}
		missing = append(missing, d)
		if filepath.Dir(d) == d {
			break
		}
	}
	var created []string
	for i := len(missing) - 1; i >= 0; i-- {
		// Its parent exists now, so MkdirAll creates exactly this level.
		if err := a.fs.MkdirAll(missing[i], 0o700); err != nil {
			return created, err
		}
		created = append(created, missing[i])
	}
	if len(missing) == 0 {
		if err := a.fs.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	return created, nil
}

// snapshotLchown is os.Lchown; tests replace it to see what is chowned.
var snapshotLchown = os.Lchown

// snapshotChown gives files tw created in the user's home back to the user
// who ran sudo; a root-owned 0600 file there could not be read by the
// same user's `tw snapshot diff` later. Without sudo it does nothing.
func (a *app) snapshotChown(paths ...string) {
	uid, gid, ok := a.snapshotSudoOwner()
	if !ok {
		return
	}
	for _, p := range paths {
		if err := snapshotLchown(p, uid, gid); err != nil {
			a.log.Debug("snapshot chown", "path", p, "err", err)
		}
	}
}

// snapshotSudoOwner is the uid and gid of the user who ran sudo (also
// used by tw share --receive); ok is false without sudo.
func (a *app) snapshotSudoOwner() (uid, gid int, ok bool) {
	if a.id.SudoUser == "" {
		return 0, 0, false
	}
	uid, err1 := strconv.Atoi(a.getenv("SUDO_UID"))
	gid, err2 := strconv.Atoi(a.getenv("SUDO_GID"))
	return uid, gid, err1 == nil && err2 == nil
}

func snapshotFSErr(err error, what string) error {
	if errors.Is(err, fs.ErrPermission) {
		return apperr.Wrap(apperr.CodePermissionDenied, err, "%s", what)
	}
	return apperr.Wrap(apperr.CodeInternal, err, "%s", what)
}

func snapshotCounts(s snapshot.Snapshot) map[string]int {
	counts := map[string]int{}
	for _, sec := range snapshot.Sections {
		if s.Collected(sec) {
			counts[sec] = len(snapshot.Items(s, sec))
		}
	}
	return counts
}

// ---------------------------------------------------------------------------
// collect: the same helpers as the other commands (no second code path)

// snapshotCollect gathers the machine's state now. Every section that
// cannot be read (no systemd, docker or dpkg, a permission problem)
// becomes a warning and is marked skipped; collecting never fails.
func (a *app) snapshotCollect(ctx context.Context) (snapshot.Snapshot, []string) {
	s := snapshot.Snapshot{
		Format: snapshot.FormatVersion, TakenAt: snapshotNow().UTC().Truncate(time.Second),
		AsRoot: a.id.IsRoot,
	}
	var warnings []string
	skip := func(section string, err error) {
		s.Skip(section)
		warnings = append(warnings, section+" skipped: "+err.Error())
	}

	if b, err := a.fs.ReadFile("/proc/sys/kernel/hostname"); err == nil {
		s.Hostname = strings.TrimSpace(string(b))
	}
	if b, err := a.fs.ReadFile("/proc/sys/kernel/osrelease"); err == nil {
		s.Kernel = strings.TrimSpace(string(b))
	} else {
		skip(snapshot.SectionKernel, err)
	}

	if p, err := a.snapshotPorts(ctx); err == nil {
		s.Ports = p
	} else {
		skip(snapshot.SectionPorts, err)
	}
	if p, err := a.snapshotPackages(ctx); err == nil {
		s.Packages = p
	} else {
		skip(snapshot.SectionPackages, err)
	}
	if sv, err := a.snapshotServices(ctx); err == nil {
		s.Services = sv
	} else {
		skip(snapshot.SectionServices, err)
	}

	rep, w := a.cronReport(ctx)
	warnings = append(warnings, w...)
	for _, j := range rep.Jobs {
		sched := j.Expression // as written: stable across tw versions
		if sched == "" {
			sched = j.Schedule
		}
		s.Jobs = append(s.Jobs, snapshot.Job{Kind: j.Kind, Source: j.Source, Schedule: sched, Command: snapshot.RedactCommand(j.Command), User: j.User})
	}

	drep, w, err := a.dockerReport(ctx)
	switch {
	case err != nil:
		skip(snapshot.SectionContainers, err)
	case !drep.Available:
		s.Skip(snapshot.SectionContainers)
		warnings = append(warnings, w...) // "docker skipped: ..."
	default:
		// Docker's other warnings are about stats and log sizes, which a
		// snapshot does not keep: left out.
		for _, c := range drep.Containers {
			s.Containers = append(s.Containers, snapshot.Container{Name: c.Name, Image: c.Image, State: c.State})
		}
	}

	if b, err := a.fs.ReadFile("/proc/mounts"); err == nil {
		s.Mounts = snapshot.ParseMounts(b)
	} else {
		skip(snapshot.SectionMounts, err)
	}
	if b, err := a.fs.ReadFile("/etc/passwd"); err == nil {
		s.Users = snapshot.ParsePasswd(b)
	} else {
		skip(snapshot.SectionUsers, err)
	}
	s.Normalize()
	return s, warnings
}

// snapshotPorts lists listening sockets with tw ports' code. UDP sockets
// on a port of the kernel's ephemeral range are left out: those are
// clients (DNS lookups, browsers), not services, and change every minute.
func (a *app) snapshotPorts(ctx context.Context) ([]snapshot.Port, error) {
	res, _, err := ports.List(ctx, a.portsDeps(), ports.Options{})
	if err != nil {
		return nil, err
	}
	rng, _ := a.fs.ReadFile("/proc/sys/net/ipv4/ip_local_port_range")
	lo, hi := snapshot.EphemeralRange(rng)
	var out []snapshot.Port
	for _, sk := range res.Sockets {
		if !sk.Listening() {
			continue
		}
		if strings.HasPrefix(sk.Proto, "udp") && sk.Port >= lo && sk.Port <= hi {
			continue
		}
		out = append(out, snapshot.Port{Proto: sk.Proto, Address: sk.Address, Port: sk.Port, Process: sk.Process})
	}
	return out, nil
}

// snapshotPackages runs dpkg-query. Without dpkg (not Debian) the section
// is skipped.
func (a *app) snapshotPackages(ctx context.Context) ([]snapshot.Package, error) {
	if _, err := a.runner.LookPath("dpkg-query"); err != nil {
		return nil, errors.New("dpkg-query is not installed (not a Debian system?)")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := a.runner.Output(ctx, platform.Cmd{
		Name: "dpkg-query", Args: []string{"-W", "-f=" + snapshot.DpkgFormat}, Env: []string{"LC_ALL=C"},
	})
	if err != nil {
		return nil, err
	}
	return snapshot.ParseDpkg(out), nil
}

// snapshotServices reads the system's services: the unit files (enabled
// or not) and the loaded units (their state).
func (a *app) snapshotServices(ctx context.Context) ([]snapshot.Service, error) {
	client := a.systemd(systemd.Scope{})
	if err := client.Available("systemctl"); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, systemd.DefaultTimeout)
	defer cancel()
	// list-unit-files has no helper in internal/systemd; it runs with the
	// same environment systemd.Client uses, so the output is plain JSON.
	out, err := a.runner.Output(ctx, platform.Cmd{
		Name: "systemctl",
		Args: []string{"--no-pager", "list-unit-files", "--type=service", "--output=json"},
		Env:  []string{"LC_ALL=C", "SYSTEMD_COLORS=0", "SYSTEMD_PAGER="},
	})
	if err != nil {
		return nil, err
	}
	files, err := snapshot.ParseUnitFiles(out)
	if err != nil {
		return nil, err
	}
	loaded, err := client.ListUnits(ctx, systemd.UnitQuery{Type: "service", All: true})
	if err != nil {
		return nil, err
	}
	return snapshot.MergeServices(files, loaded), nil
}

// ---------------------------------------------------------------------------
// list, diff, rm (list and diff are shared with the MCP snapshot tool)

// snapshotListResult is `data` for `tw snapshot list`.
type snapshotListResult struct {
	Dir       string           `json:"dir"`
	Snapshots []snapshot.Entry `json:"snapshots"` // oldest first
}

func (a *app) snapshotList() (snapshotListResult, []string, error) {
	dir, err := a.snapshotDir()
	if err != nil {
		return snapshotListResult{}, nil, err
	}
	entries, warnings, err := snapshot.List(a.fs, dir)
	if err != nil {
		return snapshotListResult{}, nil, snapshotFSErr(err, "listing snapshots")
	}
	return snapshotListResult{Dir: dir, Snapshots: entries}, warnings, nil
}

// snapshotResolve finds the snapshot a user named, as an apperr.
func snapshotResolve(entries []snapshot.Entry, ref string, strict bool) (snapshot.Entry, error) {
	e, err := snapshot.Resolve(entries, ref, strict)
	var amb *snapshot.AmbiguousError
	switch {
	case errors.As(err, &amb):
		return e, apperr.Usage("%s", err.Error())
	case err != nil:
		return e, apperr.New(apperr.CodeNotFound, "%s", err.Error())
	}
	return e, nil
}

// snapshotDiff compares refs[0] (default: the latest) with refs[1]
// (default: the machine now). Reading only: nothing is saved.
func (a *app) snapshotDiff(ctx context.Context, refs []string) (snapshot.Diff, []string, error) {
	list, warnings, err := a.snapshotList()
	if err != nil {
		return snapshot.Diff{}, nil, err
	}
	load := func(ref string) (snapshot.Snapshot, snapshot.Ref, error) {
		e, err := snapshotResolve(list.Snapshots, ref, false)
		if err != nil {
			return snapshot.Snapshot{}, snapshot.Ref{}, err
		}
		s, err := snapshot.Load(a.fs, filepath.Join(list.Dir, e.File))
		if err != nil {
			return s, snapshot.Ref{}, apperr.Wrap(apperr.CodeInternal, err, "")
		}
		return s, snapshot.RefOf(s, e.File), nil
	}

	var from snapshot.Snapshot
	var fromRef snapshot.Ref
	if len(refs) == 0 {
		if len(list.Snapshots) == 0 {
			return snapshot.Diff{}, warnings, apperr.New(apperr.CodeNotFound, "no snapshots yet: take one with tw snapshot [name]")
		}
		refs = []string{list.Snapshots[len(list.Snapshots)-1].File}
	}
	if from, fromRef, err = load(refs[0]); err != nil {
		return snapshot.Diff{}, warnings, err
	}
	var to snapshot.Snapshot
	var toRef snapshot.Ref
	if len(refs) == 2 {
		if to, toRef, err = load(refs[1]); err != nil {
			return snapshot.Diff{}, warnings, err
		}
	} else {
		stop := a.out.Spinner("collecting the machine's state")
		var w []string
		to, w = a.snapshotCollect(ctx)
		stop()
		warnings = append(warnings, w...)
		toRef = snapshot.RefOf(to, "")
	}
	d, w := snapshot.Compare(from, to, fromRef, toRef)
	return d, append(warnings, w...), nil
}

func (a *app) snapshotRm(ctx context.Context, ref string) error {
	list, _, err := a.snapshotList()
	if err != nil {
		return err
	}
	e, err := snapshotResolve(list.Snapshots, ref, true)
	if err != nil {
		return err
	}
	path := filepath.Join(list.Dir, e.File)
	plan := confirm.Plan{
		Tool:    "snapshot",
		Summary: "delete snapshot " + e.File,
		Actions: []confirm.Action{{
			ID: confirm.ID("snapshot", "rm", e.File), Kind: confirm.KindDelete, Target: path,
			Description: "delete snapshot " + e.File, Bytes: e.Size,
		}},
	}
	return a.runPlan(ctx, plan, func(context.Context, confirm.Action) error {
		// Checked again right before deleting: still a regular file (not a
		// symlink or folder put there since the plan was shown).
		fi, err := a.fs.Lstat(path)
		if err != nil {
			return err
		}
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("%s is no longer a regular file; not deleting it", path)
		}
		return a.snapshotRemove(path)
	}, false)
}

// snapshotRemove deletes one file with os.Remove, never RemoveAll: the
// executor has just checked it is a regular file, and os.Remove fails
// rather than deleting a tree if that changed. platform.FS has no Remove,
// so the path is resolved the way OSFS does (inside Root in tests).
func (a *app) snapshotRemove(path string) error {
	if o, ok := a.fs.(platform.OSFS); ok {
		if o.Root != "" {
			path = filepath.Join(o.Root, path)
		}
		return os.Remove(path)
	}
	return a.fs.RemoveAll(path) // fakes without a real disk
}

// ---------------------------------------------------------------------------
// rendering

func renderSnapshotSaved(r *output.Renderer, res snapshotSaveResult) {
	if res.DryRun {
		r.Note("dry run: would save %s", res.Path)
	} else {
		r.Success("saved %s", res.Path)
	}
	kv := make([]output.KV, 0, len(snapshot.Sections)+1)
	for _, sec := range snapshot.Sections {
		v := "not collected"
		if n, ok := res.Counts[sec]; ok {
			v = strconv.Itoa(n)
		}
		kv = append(kv, output.KV{Key: sec, Value: v})
	}
	who := "no (run with sudo to see every crontab and process name)"
	if res.AsRoot {
		who = "yes"
	}
	kv = append(kv, output.KV{Key: "as root", Value: who})
	r.KVs(kv)
}

// renderSnapshotList shows times in loc (the local zone; UTC in tests).
func renderSnapshotList(r *output.Renderer, res snapshotListResult, loc *time.Location) {
	if len(res.Snapshots) == 0 {
		r.Note("no snapshots yet: take one with tw snapshot [name]")
		return
	}
	rows := make([][]string, 0, len(res.Snapshots))
	for _, e := range res.Snapshots {
		root := "-"
		if e.AsRoot {
			root = "yes"
		}
		rows = append(rows, []string{e.File, dash(e.Name), e.TakenAt.In(loc).Format("2006-01-02 15:04:05"), root, units.FormatSize(e.Size)})
	}
	r.Table(output.Table{Headers: []string{"File", "Name", "Taken", "Root", "Size"}, Rows: rows})
}

func renderSnapshotDiff(r *output.Renderer, d snapshot.Diff) {
	to := "now"
	if d.To.File != "" {
		to = d.To.File
	}
	r.Title(fmt.Sprintf("%s → %s", d.From.File, to))
	if d.Changes == 0 {
		r.Note("no changes")
		return
	}
	for _, s := range d.Sections {
		if s.Count() == 0 {
			continue
		}
		r.Line("%s: %d added, %d removed, %d changed", s.Section, len(s.Added), len(s.Removed), len(s.Changed))
		for _, it := range s.Added {
			r.Line("  %s %s  %s", r.Status(output.LevelOK, "+"), it.Key, it.Value)
		}
		for _, it := range s.Removed {
			r.Line("  %s %s  %s", r.Status(output.LevelBad, "-"), it.Key, it.Value)
		}
		for _, c := range s.Changed {
			r.Line("  %s %s  %s → %s", r.Status(output.LevelWarn, "~"), c.Key, c.From, c.To)
		}
	}
	r.Line("%d change(s)", d.Changes)
}
