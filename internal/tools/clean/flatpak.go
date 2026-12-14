package clean

import (
	"context"
	"fmt"
	"strings"

	"github.com/shariffcc/toolwright/internal/platform"
)

// flatpakHint is the command that removes unused runtimes. tw never runs
// it: like docker's prune, it removes whatever flatpak considers unused at
// the moment it runs, which may differ from any preview.
const flatpakHint = "flatpak uninstall --unused"

// flatpak reports installed runtimes with the hint above. It is report only:
// flatpak (1.14) has no read-only command that lists exactly which refs
// `uninstall --unused` would remove. Working it out from `flatpak list`
// would be a guess: extensions such as Platform.GL.default or app plugins
// are not any app's runtime but are still in use, and runtimes the user
// installed on purpose are pinned. So there are no per-ref actions and no
// size estimate, only a note.
func (b *builder) flatpak(ctx context.Context) planned {
	if _, err := b.d.Runner.LookPath("flatpak"); err != nil {
		// Most machines have no flatpak; that is not worth a warning.
		return planned{summary: CategorySummary{Name: CatFlatpak, ActionIDs: []string{}, Skipped: "flatpak not installed"}}
	}
	out, err := b.d.Runner.Output(ctx, platform.Cmd{
		Name: "flatpak", Args: []string{"list", "--runtime", "--columns=ref"}, Env: cEnv,
	})
	if err != nil {
		return skipped(CatFlatpak, "cannot list runtimes: "+err.Error())
	}
	n := countRefs(string(out))
	p := newPlanned(CatFlatpak, nil)
	if n == 0 {
		p.summary.Detail = "no runtimes installed"
		return p
	}
	p.summary.Detail = fmt.Sprintf("%d runtimes installed (not removed: run `%s`)", n, flatpakHint)
	p.notes = []string{fmt.Sprintf(
		"flatpak: %d runtimes installed; tw does not remove unused ones. Run `%s` to review and remove them",
		n, flatpakHint)}
	return p
}

// countRefs counts the non-empty lines of `flatpak list --columns=ref`
// (one ref such as org.freedesktop.Platform/x86_64/24.08 per line).
func countRefs(out string) int {
	n := 0
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(strings.TrimSpace(line), "/") {
			n++
		}
	}
	return n
}
