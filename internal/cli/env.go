package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/tools/env"
)

func newEnvCmd(a *app) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "env [dir]",
		Short: "Check .env files against .env.example and look for leaked secrets",
		Long: "Compare .env (and .env.* variants) with .env.example: missing keys, extra\n" +
			"keys, empty values. Warn when .env files are not git-ignored or are\n" +
			"tracked, and scan staged files for secrets (AWS keys, private keys,\n" +
			"tokens). Exit code 3 on problems, so it works in CI and git hooks.",
		Example: "  tw env\n  tw env ./api --json\n  tw env hook install",
		Args:    usageArgs(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := "."
			if len(args) == 1 {
				dir = args[0]
			}
			rep, err := env.Check(cmd.Context(), env.Deps{FS: a.fs, Runner: a.runner}, dir)
			if err != nil {
				return err
			}
			var checkErr error
			if rep.Failed() {
				checkErr = apperr.New(apperr.CodeCheckFailed, "%d problem(s) found", rep.Problems)
			}
			return a.emit(result{
				Data:  rep,
				Err:   checkErr,
				Human: func(r *output.Renderer) { renderEnv(r, rep, a.flags.Quiet) },
			})
		},
	}
	hook := &cobra.Command{
		Use:   "hook",
		Short: "Manage the git pre-commit hook that runs tw env",
		Args:  usageArgs(cobra.NoArgs),
	}
	hook.AddCommand(&cobra.Command{
		Use:   "install [dir]",
		Short: "Add a pre-commit hook that runs `tw env` (never overwrites a hook)",
		Long: "Write .git/hooks/pre-commit (or core.hooksPath) so every commit runs\n" +
			"`tw env --quiet`. An existing pre-commit hook is never overwritten.",
		Example: "  tw env hook install --dry-run\n  tw env hook install",
		Args:    usageArgs(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := "."
			if len(args) == 1 {
				dir = args[0]
			}
			plan, run, err := env.PlanHookInstall(cmd.Context(), env.Deps{FS: a.fs, Runner: a.runner}, dir)
			if err != nil {
				return err
			}
			return a.runPlan(cmd.Context(), plan, run, false)
		},
	})
	cmd.AddCommand(hook)
	return cmd
}

// renderEnv prints the findings grouped by file. With --quiet (as in the git
// hook) only problems are printed, so a clean check prints nothing.
func renderEnv(r *output.Renderer, rep env.Report, quiet bool) {
	if !quiet {
		var files []string
		for _, f := range rep.Files {
			if f.Role == env.RoleEnv {
				files = append(files, fmt.Sprintf("%s (%d keys)", f.Name, f.Keys))
			}
		}
		title := rep.Dir
		if rep.Template != "" {
			title += " · template: " + rep.Template
		}
		r.Title(title)
		if len(files) > 0 {
			r.Line("  files: %s", strings.Join(files, ", "))
		}
		r.Blank()
	}

	for _, f := range rep.Findings {
		if quiet && f.Severity != env.SeverityProblem {
			continue
		}
		where := f.File
		if where != "" && f.Line > 0 {
			where = fmt.Sprintf("%s:%d", f.File, f.Line)
		}
		mark := r.Status(output.LevelDim, "·")
		if f.Severity == env.SeverityProblem {
			mark = r.Status(output.LevelBad, "✗")
		}
		if where != "" {
			r.Line("%s %s  %s", mark, where, f.Message)
		} else {
			r.Line("%s %s", mark, f.Message)
		}
		if f.Fix != "" && f.Severity == env.SeverityProblem {
			r.Line("    %s", r.Status(output.LevelDim, "→ "+f.Fix))
		}
	}

	if quiet {
		return
	}
	if len(rep.Findings) > 0 {
		r.Blank()
	}
	if rep.Problems == 0 {
		r.Line("%s no problems", r.Status(output.LevelOK, "✓"))
	} else {
		r.Line("%s %d problem(s)", r.Status(output.LevelBad, "✗"), rep.Problems)
	}
}
