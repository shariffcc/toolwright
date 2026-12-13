package cli

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/dockerx"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/tools/disk"
	"github.com/shariffcc/toolwright/internal/units"
)

func newDiskCmd(a *app) *cobra.Command {
	var (
		top       int
		minSize   string
		olderThan string
	)
	cmd := &cobra.Command{
		Use:   "disk [path]",
		Short: "Find what is using disk space and delete it interactively",
		Long: "Summarize the largest directories under a path (default: your home) and\n" +
			"find known space hogs (node_modules, build output, caches, virtualenvs).\n" +
			"Docker, journal logs, apt cache and old snaps are reported with a hint to\n" +
			"`tw clean`. On a terminal you can then pick directories to delete; nothing\n" +
			"is deleted without that selection and a confirmation.",
		Example: "  tw disk\n  tw disk ~/projects --min-size 500M\n  tw disk --older-than 30d --json",
		Args:    usageArgs(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			path := ""
			if len(args) == 1 {
				path = args[0]
			}
			opts, err := a.diskOptions(path, top, minSize, olderThan)
			if err != nil {
				return err
			}
			deps := a.diskDeps()
			stop := a.out.Spinner("measuring disk usage")
			rep, err := disk.Scan(cmd.Context(), deps, opts)
			stop()
			if err != nil {
				return err
			}

			// Reporting only, unless a human at a terminal can pick what to
			// delete: --yes or a script must never delete a whole list.
			if !a.interactive() || len(candidates(rep)) == 0 {
				return a.emit(result{Data: rep, Human: func(r *output.Renderer) { renderDisk(r, rep) }})
			}
			renderDisk(a.out, rep)
			return a.diskDelete(cmd.Context(), deps, rep)
		},
	}
	f := cmd.Flags()
	f.IntVar(&top, "top", disk.DefaultTop, "how many entries to show per list")
	f.StringVar(&minSize, "min-size", "", "hide entries smaller than this (e.g. 100M, 1G)")
	f.StringVar(&olderThan, "older-than", "", "only show space hogs unchanged for this long (e.g. 30d)")
	return cmd
}

// diskOptions validates the scan options shared by `tw disk` and the MCP
// disk tool. path "" means the home directory.
func (a *app) diskOptions(path string, top int, minSize, olderThan string) (disk.Options, error) {
	opts := disk.Options{Top: top}
	if path != "" {
		opts.Path = a.id.ExpandHome(path)
	}
	if minSize != "" {
		n, err := units.ParseSize(minSize)
		if err != nil {
			return opts, apperr.Usage("--min-size: %s", err.Error())
		}
		opts.MinSize = n
	}
	if olderThan != "" {
		d, err := units.ParseDuration(olderThan)
		if err != nil {
			return opts, apperr.Usage("--older-than: %s", err.Error())
		}
		opts.OlderThan = d
	}
	if top < 1 {
		return opts, apperr.Usage("--top must be at least 1")
	}
	return opts, nil
}

func (a *app) diskDeps() disk.Deps {
	return disk.Deps{
		FS:       a.fs,
		Runner:   a.runner,
		Docker:   dockerx.New(dockerx.SocketFromEnv(a.getenv)),
		Identity: a.id,
	}
}

// candidates are the paths offered for deletion: hogs first, then the
// largest directories.
func candidates(rep disk.Report) []string {
	var paths []string
	for _, h := range rep.Hogs {
		paths = append(paths, h.Path)
	}
	for _, e := range rep.Largest {
		paths = append(paths, e.Path)
	}
	return paths
}

// diskDelete lets the user pick directories (none picked at the start),
// then runs the delete plan through the shared confirm flow, which always
// asks a final yes/no for tw disk.
func (a *app) diskDelete(ctx context.Context, deps disk.Deps, rep disk.Report) error {
	offer := disk.PlanDelete(candidates(rep), rep).Runnable()
	if len(offer) == 0 {
		return nil
	}
	a.out.Blank()
	ids, err := huhPrompter{in: a.stdin, out: a.stderr, startEmpty: true}.Select(ctx,
		"Select directories to delete (space to pick, enter to continue; none = done)", offer)
	if errors.Is(err, confirm.ErrUserAborted) {
		return nil // Esc / Ctrl-C at the picker: nothing to do, not an error
	}
	if err != nil {
		return err
	}
	chosen := map[string]bool{}
	for _, id := range ids {
		chosen[id] = true
	}
	var paths []string
	for _, act := range offer {
		if chosen[act.ID] {
			paths = append(paths, act.Target)
		}
	}
	if len(paths) == 0 {
		a.out.Note("nothing selected: nothing was changed")
		return nil
	}
	// Deleting directories is the riskiest thing tw does, so the final
	// yes/no is always asked here, even with --yes.
	yes := a.flags.Yes
	a.flags.Yes = false
	defer func() { a.flags.Yes = yes }()
	return a.runPlan(ctx, disk.PlanDelete(paths, rep), disk.Executor(deps, rep), false)
}

func renderDisk(r *output.Renderer, rep disk.Report) {
	r.Title(rep.Path + " · " + units.FormatSize(rep.TotalBytes) + " in " + strconv.FormatInt(rep.Files, 10) + " files")
	if len(rep.Largest) > 0 {
		rows := make([][]string, 0, len(rep.Largest))
		for _, e := range rep.Largest {
			rows = append(rows, []string{tildePath(rep.Home, e.Path), units.FormatSize(e.Bytes), strconv.FormatInt(e.Files, 10)})
		}
		r.Table(output.Table{Headers: []string{"Directory", "Size", "Files"}, Rows: rows})
	}
	if len(rep.Hogs) > 0 {
		r.Blank()
		title := "Space hogs"
		if rep.HogsCount > len(rep.Hogs) {
			title += " (top " + strconv.Itoa(len(rep.Hogs)) + " of " + strconv.Itoa(rep.HogsCount) + ")"
		}
		r.Title(title + " · " + units.FormatSize(rep.HogsBytes))
		rows := make([][]string, 0, len(rep.Hogs))
		for _, h := range rep.Hogs {
			rows = append(rows, []string{h.Kind, tildePath(rep.Home, h.Path), units.FormatSize(h.Bytes),
				units.FormatAge(time.Duration(h.AgeSeconds) * time.Second)})
		}
		r.Table(output.Table{Headers: []string{"Kind", "Path", "Size", "Unchanged"}, Rows: rows})
	}
	if len(rep.System) > 0 {
		r.Blank()
		r.Title("System (clean with tw clean)")
		rows := make([][]string, 0, len(rep.System))
		for _, s := range rep.System {
			size, hint := units.FormatSize(s.Bytes), s.Hint
			if !s.Available {
				size, hint = "-", r.Status(output.LevelDim, s.Detail)
			}
			rows = append(rows, []string{s.Category, size, hint})
		}
		r.Table(output.Table{Headers: []string{"Category", "Size", "Clean with"}, Rows: rows})
	}
	if rep.Errors > 0 {
		r.Line("%s", r.Status(output.LevelDim, strconv.FormatInt(rep.Errors, 10)+" entries could not be read (try sudo)"))
	}
}

// tildePath shortens paths under home to ~/... for display.
func tildePath(home, p string) string {
	if home != "" && home != "/" && len(p) > len(home) && p[:len(home)] == home && p[len(home)] == '/' {
		return "~" + p[len(home):]
	}
	if p == home && home != "" {
		return "~"
	}
	return p
}
