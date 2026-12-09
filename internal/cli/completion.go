package cli

import (
	"bytes"
	"io"

	"github.com/spf13/cobra"

	"github.com/shariffcc/toolwright/internal/apperr"
)

// completionScript is the JSON shape of `tw completion <shell> --json`.
type completionScript struct {
	Shell  string `json:"shell"`
	Script string `json:"script"`
}

func newCompletionCmd(a *app) *cobra.Command {
	return &cobra.Command{
		Use:   "completion bash|zsh|fish",
		Short: "Print a shell completion script",
		Long: `Print a shell completion script to stdout.

  bash:  tw completion bash > ~/.local/share/bash-completion/completions/tw
  zsh:   tw completion zsh  > "${fpath[1]}/_tw"
  fish:  tw completion fish > ~/.config/fish/completions/tw.fish

The .deb package installs these system-wide, so this is only needed for
manual installs.`,
		ValidArgs: []string{"bash", "zsh", "fish"},
		Args:      usageArgs(cobra.MatchAll(cobra.ExactArgs(1), cobra.OnlyValidArgs)),
		RunE: func(cmd *cobra.Command, args []string) error {
			var buf bytes.Buffer
			if err := writeCompletion(cmd.Root(), args[0], &buf); err != nil {
				return err
			}
			if a.flags.JSON {
				return a.emit(result{Data: completionScript{Shell: args[0], Script: buf.String()}})
			}
			_, err := a.stdout.Write(buf.Bytes())
			return err
		},
	}
}

// writeCompletion generates the completion script for shell.
func writeCompletion(root *cobra.Command, shell string, w io.Writer) error {
	switch shell {
	case "bash":
		return root.GenBashCompletionV2(w, true)
	case "zsh":
		return root.GenZshCompletion(w)
	case "fish":
		return root.GenFishCompletion(w, true)
	default:
		return apperr.Usage("unsupported shell %q (use bash, zsh or fish)", shell)
	}
}
