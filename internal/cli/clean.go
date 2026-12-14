package cli

import (
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/dockerx"
	"github.com/shariffcc/toolwright/internal/tools/clean"
	"github.com/shariffcc/toolwright/internal/units"
)

func newCleanCmd(a *app) *cobra.Command {
	var (
		only, skip []string
		olderThan  string
	)
	cmd := &cobra.Command{
		Use:   "clean",
		Short: "Safe one-shot cleanup with an itemized preview",
		Long: "Reclaim space with a preview of every item and its estimated size:\n" +
			"  apt        apt cache (apt-get clean)\n" +
			"  packages   orphaned packages (apt's own autoremove list)\n" +
			"  kernels    old kernels (apt's autoremove decides; tw never picks)\n" +
			"  journal    journald logs older than [clean] journal_keep (7d)\n" +
			"  snaps      disabled old snap revisions\n" +
			"  docker     stopped containers and dangling images, each by ID\n" +
			"             (build cache and volumes are reported, never removed)\n" +
			"  node_modules  untouched for [clean] node_modules_older_than (30d)\n" +
			"             under [general] project_roots\n" +
			"  caches     npm, pnpm, yarn, go build and pip caches, thumbnails\n" +
			"  flatpak    report only: hint to run `flatpak uninstall --unused`\n" +
			"  trash      Trash items deleted more than [clean] trash_older_than\n" +
			"             (30d) ago; only with --only trash, never by default\n" +
			"System items (apt, packages, kernels, journal, snaps) need sudo.",
		Example: "  tw clean --dry-run\n  tw clean --only docker,caches\n  sudo tw clean --skip kernels\n  tw clean --only node_modules --older-than 60d --yes\n  tw clean --only trash --dry-run",
		Args:    usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := a.config()
			if err != nil {
				return err
			}
			opts := clean.Options{
				Only:                 only,
				Skip:                 skip,
				NodeModulesOlderThan: cfg.NodeModulesAge(),
				JournalKeep:          cfg.JournalKeepDuration(),
				ProjectRoots:         a.existingDefaultRoots(cfg.General.ProjectRoots),
				TrashOlderThan:       cfg.TrashAge(),
			}
			if olderThan != "" {
				d, err := units.ParseDuration(olderThan)
				if err != nil {
					return apperr.Usage("--older-than: %s", err.Error())
				}
				if d <= 0 {
					return apperr.Usage("--older-than must be more than 0 (e.g. 30d)")
				}
				// One age flag for both age-based categories; each only
				// applies when its category is selected.
				opts.NodeModulesOlderThan = d
				opts.TrashOlderThan = d
			}

			deps := clean.Deps{
				FS:       a.fs,
				Runner:   a.runner,
				Docker:   dockerx.New(dockerx.SocketFromEnv(a.getenv)),
				Identity: a.id,
				Now:      time.Now,
			}
			stop := a.out.Spinner("looking for things to clean")
			res, err := clean.Build(cmd.Context(), deps, opts)
			stop()
			if err != nil {
				return err
			}

			for _, w := range res.Warnings {
				a.out.Warn("%s", w)
			}
			for _, n := range res.Notes {
				a.out.Note("%s", n)
			}
			if len(res.NeedsSudo) > 0 {
				a.out.Note("needs root: %s (run `sudo tw clean --only %s`)",
					strings.Join(res.NeedsSudo, ", "), strings.Join(res.NeedsSudo, ","))
			}
			// Warnings are already on stderr; --json gets them too. Notes
			// (e.g. the flatpak hint) are informational and stay out of
			// "warnings", so a script checking for no warnings keeps working.
			return a.runPlanWarn(cmd.Context(), res.Plan, clean.Executor(deps, opts), true, res.Warnings)
		},
	}
	f := cmd.Flags()
	f.StringSliceVar(&only, "only", nil, "clean only these categories (comma-separated): "+strings.Join(clean.Categories, ", "))
	f.StringSliceVar(&skip, "skip", nil, "leave out these categories (comma-separated)")
	f.StringVar(&olderThan, "older-than", "", "node_modules untouched, or trash items deleted, this long ago (overrides the config, e.g. 60d)")
	return cmd
}

// existingDefaultRoots drops project roots that don't exist when they come
// from the built-in defaults (~/projects, ~/code, ~/src): most machines have
// only some of them, and warning about the rest is noise. Roots the user set
// in a config file are kept, so a typo there is still reported.
func (a *app) existingDefaultRoots(roots []string) []string {
	if a.cfgSrc.Exists {
		return roots
	}
	var out []string
	for _, r := range roots {
		if info, err := a.fs.Stat(a.id.ExpandHome(r)); err == nil && info.IsDir() {
			out = append(out, r)
		}
	}
	return out
}
