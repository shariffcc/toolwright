package cli

import (
	"os/user"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/dockerx"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/tools/doctor"
)

func newDoctorCmd(a *app) *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Check the environment and suggest fixes",
		Long: "Check that the tools and permissions Toolwright's commands rely on are\n" +
			"available (git, docker socket access, sudo, apt, journalctl...).\n" +
			"Exit code 3 if a check fails.",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			stop := a.out.Spinner("checking environment")
			report := doctor.Run(cmd.Context(), doctor.Deps{
				FS:         a.fs,
				Runner:     a.runner,
				Docker:     dockerx.New(dockerx.SocketFromEnv(a.getenv)),
				Identity:   a.id,
				Groups:     currentGroups,
				ConfigPath: a.cfgSrc.Path,
				ConfigErr:  a.cfgErr,
				StateDir:   filepath.Join(a.id.StateDir(a.getenv), "toolwright"),
			})
			stop()

			var err error
			if n := report.Counts[doctor.StatusFail]; n > 0 {
				err = apperr.New(apperr.CodeCheckFailed, "%d check(s) failed", n)
			}
			return a.emit(result{
				Data:  report,
				Err:   err,
				Human: func(r *output.Renderer) { renderDoctor(r, report) },
			})
		},
	}
}

func renderDoctor(r *output.Renderer, rep doctor.Report) {
	rows := make([][]string, 0, len(rep.Checks))
	var fixes []doctor.Check
	for _, c := range rep.Checks {
		rows = append(rows, []string{c.Name, r.Status(doctorLevel(c.Status), string(c.Status)), c.Detail})
		if c.Fix != "" && c.Status != doctor.StatusOK {
			fixes = append(fixes, c)
		}
	}
	r.Table(output.Table{Headers: []string{"Check", "Status", "Detail"}, Rows: rows})
	if len(fixes) > 0 {
		r.Blank()
		r.Title("Suggested fixes")
		for _, c := range fixes {
			r.Line("  %s: %s", c.Name, c.Fix)
		}
	}
}

func doctorLevel(s doctor.Status) output.Level {
	switch s {
	case doctor.StatusOK:
		return output.LevelOK
	case doctor.StatusWarn:
		return output.LevelWarn
	case doctor.StatusFail:
		return output.LevelBad
	default:
		return output.LevelDim
	}
}

// currentGroups returns the group names of the current process user.
func currentGroups() ([]string, error) {
	u, err := user.Current()
	if err != nil {
		return nil, err
	}
	ids, err := u.GroupIds()
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(ids))
	for _, id := range ids {
		if g, err := user.LookupGroupId(id); err == nil {
			names = append(names, g.Name)
		}
	}
	return names, nil
}
