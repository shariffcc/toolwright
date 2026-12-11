package cli

import (
	"github.com/spf13/cobra"

	"github.com/shariffcc/toolwright/internal/brand"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/version"
)

func newVersionCmd(a *app) *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print version and build information",
		Args:  usageArgs(cobra.NoArgs),
		RunE: func(_ *cobra.Command, _ []string) error {
			v := version.Get()
			a.printBanner(brand.Name, "v"+v.Version)
			return a.emit(result{
				Data: v,
				Human: func(r *output.Renderer) {
					r.Title("tw " + v.Version)
					r.KVs([]output.KV{
						{Key: "commit", Value: v.Commit},
						{Key: "built", Value: v.Date},
						{Key: "go", Value: v.GoVersion},
						{Key: "platform", Value: v.Platform},
					})
				},
			})
		},
	}
}
