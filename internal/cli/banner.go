package cli

import (
	"io"

	"github.com/shariffcc/toolwright/internal/brand"
	"github.com/shariffcc/toolwright/internal/output"
)

// printBanner shows the logo above `tw` (no args) and `tw version`.
// It is decoration, so it is never printed for --json, --quiet, or when
// stdout is not a terminal (pipes and scripts see no logo at all).
func (a *app) printBanner(subtitle string) {
	if a.flags.JSON || a.flags.Quiet || !isTerminal(a.stdout) {
		return
	}
	writeBanner(a.stdout, brand.BannerOptions{
		Color:     a.out.Mode() == output.ModeStyled,
		TrueColor: brand.TrueColorTerm(a.getenv),
		Unicode:   brand.UTF8Locale(a.getenv),
		Subtitle:  subtitle,
	})
}

func writeBanner(w io.Writer, o brand.BannerOptions) {
	_, _ = io.WriteString(w, brand.Banner(o))
	_, _ = io.WriteString(w, "\n")
}
