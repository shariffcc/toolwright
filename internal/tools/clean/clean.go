// Package clean builds the plan for `tw clean`: a one-shot, safe cleanup of
// package caches, orphaned packages, old kernels (as chosen by apt), journal
// logs, disabled snap revisions, docker leftovers, stale node_modules,
// user caches and (only when asked for by name) old items in the Trash.
// Unused flatpak runtimes are reported, never removed.
//
// Build only inspects (every command it runs is read-only); the returned
// plan goes through the shared confirm flow, and Executor performs the
// approved actions.
package clean

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/dockerx"
	"github.com/shariffcc/toolwright/internal/fsize"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/units"
)

// Category names, usable in --only and --skip.
const (
	CatApt         = "apt"
	CatPackages    = "packages"
	CatKernels     = "kernels"
	CatJournal     = "journal"
	CatSnaps       = "snaps"
	CatDocker      = "docker"
	CatNodeModules = "node_modules"
	CatCaches      = "caches"
	CatFlatpak     = "flatpak" // v1.2: report only, never removes anything
	CatTrash       = "trash"   // v1.2: only when named in --only
)

// Categories lists every category in the order they are planned and shown.
var Categories = []string{CatApt, CatPackages, CatKernels, CatJournal, CatSnaps, CatDocker, CatNodeModules, CatCaches, CatFlatpak, CatTrash}

// NamedOnly are categories that never run by default: they are planned only
// when named in --only. Emptying the Trash is something a user must ask for,
// so an existing `tw clean --yes` (in a cron job, say) never starts doing it.
var NamedOnly = []string{CatTrash}

// SystemCategories need root to clean (but not to inspect).
var SystemCategories = []string{CatApt, CatPackages, CatKernels, CatJournal, CatSnaps}

// Defaults used when an Options duration is zero.
const (
	DefaultNodeModulesOlderThan = 30 * units.Day
	DefaultJournalKeep          = 7 * units.Day
	DefaultTrashOlderThan       = 30 * units.Day
)

// needsSudo is the Blocked reason for system items when not root.
const needsSudo = "needs sudo"

// Docker is the part of the docker client clean needs. *dockerx.Client
// implements it; tests use a fake daemon.
type Docker interface {
	DiskUsage(ctx context.Context) (dockerx.DiskUsage, error)
	RemoveContainer(ctx context.Context, id string) error
	RemoveImage(ctx context.Context, id string) error
}

// Deps are what clean inspects and changes.
type Deps struct {
	FS       platform.FS
	Runner   platform.Runner
	Docker   Docker // nil: docker is not checked
	Identity platform.Identity
	Now      func() time.Time // nil: time.Now
	// Progress, if set, receives each directory while caches and
	// node_modules are measured (for a spinner). Called concurrently.
	Progress func(dir string)
	// SysRoot is prepended to system paths such as /var/cache/apt.
	// "" means the real root; tests point it at a temp dir.
	SysRoot string
}

func (d Deps) now() time.Time {
	if d.Now == nil {
		return time.Now()
	}
	return d.Now()
}

// sysPath maps an absolute system path into SysRoot.
func (d Deps) sysPath(p string) string {
	if d.SysRoot == "" {
		return p
	}
	return filepath.Join(d.SysRoot, p)
}

// Options choose what to clean.
type Options struct {
	Only []string // categories to include; empty = all
	Skip []string // categories to leave out
	// NodeModulesOlderThan: only node_modules untouched for this long.
	// 0 = DefaultNodeModulesOlderThan.
	NodeModulesOlderThan time.Duration
	// JournalKeep: journal entries newer than this are kept.
	// 0 = DefaultJournalKeep.
	JournalKeep time.Duration
	// ProjectRoots are searched for node_modules ("~/" is expanded).
	ProjectRoots []string
	// TrashOlderThan: only Trash items deleted longer ago than this.
	// 0 = DefaultTrashOlderThan.
	TrashOlderThan time.Duration
}

func (o Options) withDefaults() Options {
	if o.NodeModulesOlderThan <= 0 {
		o.NodeModulesOlderThan = DefaultNodeModulesOlderThan
	}
	if o.JournalKeep <= 0 {
		o.JournalKeep = DefaultJournalKeep
	}
	if o.TrashOlderThan <= 0 {
		o.TrashOlderThan = DefaultTrashOlderThan
	}
	return o
}

// Selected validates Only and Skip and returns the chosen categories in
// display order. Entries may also be comma-separated ("apt,docker").
// An unknown name is a usage error (exit code 2). NamedOnly categories are
// chosen only when Only names them.
func (o Options) Selected() ([]string, error) {
	only, err := parseCategories(o.Only)
	if err != nil {
		return nil, err
	}
	skip, err := parseCategories(o.Skip)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, c := range Categories {
		wanted := slices.Contains(only, c) ||
			(len(only) == 0 && !slices.Contains(NamedOnly, c))
		if wanted && !slices.Contains(skip, c) {
			out = append(out, c)
		}
	}
	return out, nil
}

func parseCategories(list []string) ([]string, error) {
	var out []string
	for _, item := range list {
		for _, name := range strings.Split(item, ",") {
			name = strings.ToLower(strings.TrimSpace(name))
			if name == "" {
				continue
			}
			if name == "node-modules" { // forgive the dash spelling
				name = CatNodeModules
			}
			if !slices.Contains(Categories, name) {
				return nil, apperr.Usage("unknown clean category %q (valid: %s)", name, strings.Join(Categories, ", "))
			}
			out = append(out, name)
		}
	}
	return out, nil
}

// CategorySummary is one category's line in the report.
type CategorySummary struct {
	Name string `json:"name"`
	// Bytes is the estimated space freed, blocked actions included.
	Bytes     int64    `json:"bytes"`
	ActionIDs []string `json:"action_ids"`
	NeedsSudo bool     `json:"needs_sudo,omitempty"`
	// Skipped says why the category was not inspected ("snap not found").
	Skipped string `json:"skipped,omitempty"`
	// Detail is a short human breakdown, e.g. of docker's parts.
	Detail string `json:"detail,omitempty"`
}

// Result is what Build returns.
type Result struct {
	Plan       confirm.Plan      `json:"plan"`
	Categories []CategorySummary `json:"categories"`
	Warnings   []string          `json:"warnings"`
	// NeedsSudo lists categories with actions blocked for lack of root, so
	// the CLI can suggest: sudo tw clean --only apt,journal
	NeedsSudo []string `json:"needs_sudo"`
	// Notes are informational lines, e.g. the flatpak hint (v1.2).
	Notes []string `json:"notes"`
}

// Build inspects the machine and returns the cleanup plan. It never changes
// anything: it only reads files and runs read-only commands
// (apt-get -s, dpkg-query, journalctl --disk-usage, snap list, docker df).
func Build(ctx context.Context, d Deps, o Options) (Result, error) {
	cats, err := o.Selected()
	if err != nil {
		return Result{}, err
	}
	b := &builder{
		d:       d,
		o:       o.withDefaults(),
		scanner: fsize.NewScanner(fsize.Options{Progress: d.Progress}),
		ids:     map[string]bool{},
		added:   map[string]bool{},
		res:     Result{Warnings: []string{}, NeedsSudo: []string{}, Notes: []string{}},
	}
	b.res.Plan.Tool = "clean"

	// packages and kernels share one apt preview, so plan them together.
	both := slices.Contains(cats, CatPackages) && slices.Contains(cats, CatKernels)
	for _, c := range cats {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		switch c {
		case CatApt:
			b.add(b.apt(ctx))
		case CatPackages, CatKernels:
			if both && c == CatKernels {
				continue // already planned with packages
			}
			pkgs, kerns := b.autoremove(ctx, cats)
			if slices.Contains(cats, CatPackages) {
				b.add(pkgs)
			}
			if slices.Contains(cats, CatKernels) {
				b.add(kerns)
			}
		case CatJournal:
			b.add(b.journal(ctx))
		case CatSnaps:
			b.add(b.snaps(ctx))
		case CatDocker:
			b.add(b.docker(ctx))
		case CatNodeModules:
			b.add(b.nodeModules(ctx))
		case CatCaches:
			b.add(b.caches(ctx))
		case CatFlatpak:
			b.add(b.flatpak(ctx))
		case CatTrash:
			b.add(b.trash(ctx))
		}
	}

	var names []string
	for _, s := range b.res.Categories {
		if len(s.ActionIDs) > 0 {
			names = append(names, s.Name)
		}
		if s.NeedsSudo {
			b.res.NeedsSudo = append(b.res.NeedsSudo, s.Name)
		}
	}
	b.res.Plan.Summary = "nothing to clean"
	if len(names) > 0 {
		b.res.Plan.Summary = "clean up " + strings.Join(names, ", ")
	}
	if b.res.Plan.Actions == nil {
		b.res.Plan.Actions = []confirm.Action{}
	}
	return b.res, nil
}

// builder accumulates the plan while each category is inspected.
type builder struct {
	d       Deps
	o       Options
	scanner *fsize.Scanner  // shared, so hard-linked data is counted once
	ids     map[string]bool // IDs handed out by uniqueID
	added   map[string]bool // IDs already in the plan
	res     Result
}

// planned is one category's contribution to the plan.
type planned struct {
	summary  CategorySummary
	actions  []confirm.Action
	warnings []string
	notes    []string
}

// newPlanned summarizes a category from its actions.
func newPlanned(cat string, actions []confirm.Action) planned {
	p := planned{summary: CategorySummary{Name: cat, ActionIDs: []string{}}, actions: actions}
	for _, a := range actions {
		p.summary.Bytes += a.Bytes
		p.summary.ActionIDs = append(p.summary.ActionIDs, a.ID)
		if a.Blocked == needsSudo {
			p.summary.NeedsSudo = true
		}
	}
	return p
}

// add appends a category's actions and summary to the result. An action
// that another category already added (the combined autoremove) is not
// repeated.
func (b *builder) add(p planned) {
	for _, a := range p.actions {
		if !b.added[a.ID] {
			b.added[a.ID] = true
			b.res.Plan.Actions = append(b.res.Plan.Actions, a)
		}
	}
	if p.summary.ActionIDs == nil {
		p.summary.ActionIDs = []string{}
	}
	for _, w := range p.warnings {
		if w != "" && !slices.Contains(b.res.Warnings, w) {
			b.res.Warnings = append(b.res.Warnings, w)
		}
	}
	b.res.Notes = append(b.res.Notes, p.notes...)
	b.res.Categories = append(b.res.Categories, p.summary)
}

// skipped is a category that could not be inspected.
func skipped(cat, why string) planned {
	return planned{
		summary:  CategorySummary{Name: cat, Skipped: why},
		warnings: []string{fmt.Sprintf("%s: %s, skipping", cat, why)},
	}
}

// system marks an action as needing root when tw is not running as root.
func (b *builder) system(a confirm.Action) confirm.Action {
	if !b.d.Identity.IsRoot {
		a.Blocked = needsSudo
	}
	return a
}

// uniqueID returns id, or id plus a short hash of raw if id is already
// taken. confirm.ID lower-cases and squashes characters, so two different
// paths ("/a/My App", "/a/my-app") can map to the same ID, and a plan with
// duplicate IDs is rejected.
func (b *builder) uniqueID(id, raw string) string {
	if !b.ids[id] {
		b.ids[id] = true
		return id
	}
	sum := sha256.Sum256([]byte(raw))
	id = id + "-" + hex.EncodeToString(sum[:4])
	b.ids[id] = true
	return id
}

// tilde shortens a path under the user's home for display.
func (d Deps) tilde(p string) string {
	home := d.Identity.Home
	if home != "" && (p == home || strings.HasPrefix(p, home+"/")) {
		return "~" + strings.TrimPrefix(p, home)
	}
	return p
}
