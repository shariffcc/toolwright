package cli

import (
	"context"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/config"
	"github.com/shariffcc/toolwright/internal/mcpserver"
)

// snapshotInput is the MCP snapshot tool's input. There is deliberately no
// way to save or delete a snapshot here (PLAN §5.7): only list and diff.
type snapshotInput struct {
	Action string `json:"action,omitempty" jsonschema:"list (default): the saved snapshots; diff: what changed between a and b"`
	A      string `json:"a,omitempty" jsonschema:"diff only: the older snapshot (file name, name or unique prefix); default the latest"`
	B      string `json:"b,omitempty" jsonschema:"diff only: the newer snapshot; default the machine's state now"`
}

// registerSnapshotTools adds the read-only snapshot tool (list and diff).
// It calls the same functions as `tw snapshot list` and `tw snapshot diff`;
// a diff against "now" collects the state in memory and never saves it.
func registerSnapshotTools(srv *mcpserver.Server, t *app, _ config.Config, _ bool) {
	mcpserver.Add(srv, mcpserver.Spec{
		Name: "snapshot",
		Description: "Saved machine snapshots (listening ports, packages, services, cron jobs and timers, " +
			"containers, mounts, kernel, login users). action=list lists them; action=diff shows what was " +
			"added, removed or changed from a (default: the latest) to b (default: now). Never saves or deletes.",
	}, func(ctx context.Context, in snapshotInput) mcpserver.Outcome {
		switch in.Action {
		case "", "list":
			if in.A != "" || in.B != "" {
				return mcpserver.Outcome{Err: apperr.Usage("a and b are for action diff")}
			}
			res, warnings, err := t.snapshotList()
			return mcpserver.Outcome{Data: res, Warnings: warnings, Err: err}
		case "diff":
			var refs []string
			switch {
			case in.A == "" && in.B != "":
				return mcpserver.Outcome{Err: apperr.Usage("b needs a")}
			case in.B != "":
				refs = []string{in.A, in.B}
			case in.A != "":
				refs = []string{in.A}
			}
			d, warnings, err := t.snapshotDiff(ctx, refs)
			if err != nil {
				return mcpserver.Outcome{Warnings: warnings, Err: err}
			}
			return mcpserver.Outcome{Data: d, Warnings: warnings}
		}
		return mcpserver.Outcome{Err: apperr.Usage("action must be list or diff (saving and deleting snapshots is not available over MCP)")}
	})
}
