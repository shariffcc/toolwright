package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/shariffcc/toolwright/internal/version"
)

func newVersionCmd(a *app) *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print version and build information",
		Args:  usageArgs(cobra.NoArgs),
		RunE: func(_ *cobra.Command, _ []string) error {
			v := version.Get()
			fmt.Fprintf(a.stdout, "tw %s\n", v.Version)
			fmt.Fprintf(a.stdout, "  commit:   %s\n", v.Commit)
			fmt.Fprintf(a.stdout, "  built:    %s\n", v.Date)
			fmt.Fprintf(a.stdout, "  go:       %s\n", v.GoVersion)
			fmt.Fprintf(a.stdout, "  platform: %s\n", v.Platform)
			return nil
		},
	}
}
