package cli

import (
	"context"
	"os"
	"os/exec"

	"github.com/spf13/cobra"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/config"
	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/output"
)

func newConfigCmd(a *app) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Create, inspect and edit the config file",
		Args:  usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	cmd.AddCommand(
		newConfigPathCmd(a),
		newConfigShowCmd(a),
		newConfigInitCmd(a),
		newConfigEditCmd(a),
	)
	return cmd
}

func newConfigPathCmd(a *app) *cobra.Command {
	return &cobra.Command{
		Use:   "path",
		Short: "Print the config file location",
		Args:  usageArgs(cobra.NoArgs),
		RunE: func(_ *cobra.Command, _ []string) error {
			src := a.cfgSrc
			return a.emit(result{
				Data: src,
				Human: func(r *output.Renderer) {
					r.Line("%s", src.Path)
					if !src.Exists {
						r.Note("file does not exist yet; create it with 'tw config init'")
					}
				},
			})
		},
	}
}

// configShow is the JSON shape of `tw config show`.
type configShow struct {
	Source config.Source `json:"source"`
	Config config.Config `json:"config"`
}

func newConfigShowCmd(a *app) *cobra.Command {
	return &cobra.Command{
		Use:   "show",
		Short: "Print the effective configuration (file merged over defaults)",
		Args:  usageArgs(cobra.NoArgs),
		RunE: func(_ *cobra.Command, _ []string) error {
			cfg, err := a.config()
			if err != nil {
				return err
			}
			body, err := config.Marshal(cfg)
			if err != nil {
				return err
			}
			return a.emit(result{
				Data: configShow{Source: a.cfgSrc, Config: cfg},
				Human: func(r *output.Renderer) {
					_, _ = r.Stdout().Write(body)
					if a.cfgSrc.Exists {
						r.Note("source: %s", a.cfgSrc.Path)
					} else {
						r.Note("built-in defaults (no file at %s)", a.cfgSrc.Path)
					}
				},
			})
		},
	}
}

// configInitResult is the JSON shape of `tw config init` for a new file.
type configInitResult struct {
	Path    string `json:"path"`
	Created bool   `json:"created"`
	DryRun  bool   `json:"dry_run"`
}

func newConfigInitCmd(a *app) *cobra.Command {
	return &cobra.Command{
		Use:   "init",
		Short: "Write a commented default config file",
		Long: "Write a commented default config file. If one already exists, overwriting it\n" +
			"goes through the confirm flow and the old file is kept as config.toml.bak.",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			path := a.cfgSrc.Path
			exists, err := config.Exists(a.fs, path)
			if err != nil {
				return err
			}
			if exists {
				return a.runPlan(cmd.Context(), configOverwritePlan(path), func(context.Context, confirm.Action) error {
					if _, err := config.Backup(a.fs, path); err != nil {
						return err
					}
					return config.WriteTemplate(a.fs, path)
				}, false)
			}

			// Creating a new file destroys nothing, so no confirmation is
			// needed, but --dry-run is still honoured.
			res := configInitResult{Path: path, DryRun: a.flags.DryRun}
			if !a.flags.DryRun {
				if err := config.WriteTemplate(a.fs, path); err != nil {
					return err
				}
				res.Created = true
			}
			return a.emit(result{
				Data: res,
				Human: func(r *output.Renderer) {
					if res.DryRun {
						r.Note("dry run: would create %s", path)
						return
					}
					r.Success("created %s", path)
				},
			})
		},
	}
}

func configOverwritePlan(path string) confirm.Plan {
	return confirm.Plan{
		Tool:    "config",
		Summary: "replace existing config with defaults",
		Actions: []confirm.Action{{
			ID:          confirm.ID("config", "init", "overwrite"),
			Kind:        confirm.KindWrite,
			Target:      path,
			Description: "Overwrite config with defaults (backup: config.toml.bak)",
		}},
	}
}

func newConfigEditCmd(a *app) *cobra.Command {
	return &cobra.Command{
		Use:   "edit",
		Short: "Open the config file in your editor (creating it if needed)",
		Args:  usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if a.flags.JSON || !isTerminal(a.stdin) {
				return apperr.Usage("config edit needs an interactive terminal")
			}
			path := a.cfgSrc.Path
			exists, err := config.Exists(a.fs, path)
			if err != nil {
				return err
			}
			if !exists {
				if a.flags.DryRun {
					a.out.Note("dry run: would create %s and open it in your editor", path)
					return nil
				}
				if err := config.WriteTemplate(a.fs, path); err != nil {
					return err
				}
				a.out.Note("created %s", path)
			}
			editor, err := config.EditorCommand(a.getenv, a.runner.LookPath)
			if err != nil {
				return apperr.Wrap(apperr.CodeUsage, err, "cannot open editor")
			}
			// The editor takes over the terminal, so it gets the real
			// stdin/stdout/stderr rather than going through platform.Runner.
			ed := exec.CommandContext(cmd.Context(), editor[0], append(editor[1:], path)...)
			ed.Stdin, ed.Stdout, ed.Stderr = os.Stdin, os.Stdout, os.Stderr
			if err := ed.Run(); err != nil {
				return apperr.Wrap(apperr.CodeInternal, err, "editor exited with an error")
			}
			// Re-validate so a typo is reported right away, not on the next run.
			if _, _, err := config.Load(a.fs, path, true); err != nil {
				return err
			}
			a.out.Success("config is valid")
			return nil
		},
	}
}
