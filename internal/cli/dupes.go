package cli

import (
	"strconv"

	"github.com/spf13/cobra"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/tools/dupes"
	"github.com/shariffcc/toolwright/internal/units"
)

func newDupesCmd(a *app) *cobra.Command {
	var (
		minSize string
		del     bool
	)
	cmd := &cobra.Command{
		Use:   "dupes [dir]",
		Short: "Find duplicate files, and delete the extra copies you pick",
		Long: "List files with identical content under a directory (default: your home),\n" +
			"grouped and sorted by wasted space. Files are compared by size, then a hash\n" +
			"of the first 64 KiB, then a full SHA-256. The scan stays on one filesystem,\n" +
			"never follows symlinks, skips .git and node_modules, ignores empty files and\n" +
			"counts hard links to the same file once.\n\n" +
			"The copy to keep: " + dupes.KeepRule + ".\n\n" +
			"With --delete, the other copies are offered in a picker that starts empty;\n" +
			"--yes never deletes a duplicate. Each file is hashed again just before it\n" +
			"is deleted, together with the kept copy.",
		Example: "  tw dupes\n  tw dupes ~/Downloads --min-size 10M\n  tw dupes ~/Pictures --delete\n  tw dupes --json",
		Args:    usageArgs(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := a.config()
			if err != nil {
				return err
			}
			opts := dupes.Options{MinSize: cfg.DupesMinSize()}
			if len(args) == 1 {
				opts.Dir = a.id.ExpandHome(args[0])
			}
			if minSize != "" {
				n, err := units.ParseSize(minSize)
				if err != nil {
					return apperr.Usage("--min-size: %s", err.Error())
				}
				opts.MinSize = n
			}
			deps := dupes.Deps{Identity: a.id}

			stop := a.out.Spinner("looking for duplicate files")
			rep, err := dupes.Find(cmd.Context(), deps, opts)
			stop()
			if err != nil {
				return err
			}
			if !del {
				return a.emit(result{Data: rep, Human: func(r *output.Renderer) { renderDupes(r, rep) }})
			}

			// --delete: the shared confirm flow. Every copy is opt-in, so
			// only the interactive picker can choose one.
			plan := dupes.PlanDelete(rep)
			if a.out.Mode() != output.ModeJSON {
				renderDupes(a.out, rep)
				a.out.Blank()
			}
			if len(plan.Actions) > 0 && (a.flags.Yes || !a.interactive()) && !a.flags.DryRun {
				a.out.Note("duplicates are opt-in: --yes deletes nothing; run on a terminal and pick the copies to delete")
			}
			return a.runPlan(cmd.Context(), plan, dupes.Executor(deps, rep), true)
		},
	}
	f := cmd.Flags()
	f.StringVar(&minSize, "min-size", "", "ignore files smaller than this (default [dupes] min_size, 1M)")
	f.BoolVar(&del, "delete", false, "pick extra copies to delete (interactive; --dry-run shows the plan)")
	return cmd
}

func renderDupes(r *output.Renderer, rep dupes.Report) {
	// Printable: a file name with control characters must not be able to
	// move the cursor or rewrite what the terminal shows.
	dir := dupes.Printable(tildePath(rep.Home, rep.Dir))
	if len(rep.Groups) == 0 {
		r.Line("No duplicate files of %s or more under %s (%d files compared)",
			units.FormatSize(rep.MinSize), dir, rep.Scanned)
		dupesErrors(r, rep)
		return
	}
	r.Title(dir + " · " + strconv.Itoa(rep.Duplicates) + " extra copies in " + strconv.Itoa(len(rep.Groups)) +
		" groups · " + units.FormatSize(rep.WastedBytes) + " wasted")
	r.Line("Keep rule: %s", rep.KeepRule)
	for _, g := range rep.Groups {
		r.Blank()
		r.Line("%d copies of %s · %s wasted", len(g.Files), units.FormatSize(g.Size), units.FormatSize(g.Wasted))
		rows := make([][]string, 0, len(g.Files))
		for _, f := range g.Files {
			mark := "extra"
			if f.Keep {
				mark = r.Status(output.LevelOK, "keep")
			}
			rows = append(rows, []string{mark, dupes.Printable(tildePath(rep.Home, f.Path)), f.ModTime.Format("2006-01-02 15:04")})
		}
		r.Table(output.Table{Headers: []string{"Copy", "Path", "Modified"}, Rows: rows})
	}
	dupesErrors(r, rep)
}

func dupesErrors(r *output.Renderer, rep dupes.Report) {
	if rep.Errors > 0 {
		r.Line("%s", r.Status(output.LevelDim, strconv.FormatInt(rep.Errors, 10)+" entries could not be read (try sudo)"))
	}
}
