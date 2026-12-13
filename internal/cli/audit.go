package cli

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/audit"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/units"
)

// auditFlags are the viewer's filters, shared with the MCP audit tool.
type auditFlags struct {
	since, tool, caller string
	limit               int
}

func newAuditCmd(a *app) *cobra.Command {
	var f auditFlags
	cmd := &cobra.Command{
		Use:   "audit",
		Short: "Show the audit log of destructive actions and MCP tool calls",
		Long: "Show what tw changed (clean, kill, pull, ...) and every tool call an AI agent\n" +
			"made over MCP, from ~/.local/state/toolwright/audit.jsonl (and the rotated\n" +
			"audit.jsonl.1). The most recent entries are shown last.",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(_ *cobra.Command, _ []string) error {
			log, warnings, err := a.readAudit(f)
			if err != nil {
				return err
			}
			return a.emit(result{
				Data:     log,
				Warnings: warnings,
				Human:    func(r *output.Renderer) { renderAudit(r, log, time.Local) },
			})
		},
	}
	cmd.Flags().StringVar(&f.since, "since", "", "only entries newer than this, e.g. 1h, 1d, 2w")
	cmd.Flags().StringVar(&f.tool, "tool", "", "only this tool, e.g. clean or ports")
	cmd.Flags().StringVar(&f.caller, "caller", "", "only entries from cli or mcp")
	cmd.Flags().IntVar(&f.limit, "limit", audit.DefaultLimit, "show at most this many of the most recent entries (0 = all)")
	return cmd
}

// readAudit is shared by `tw audit` and the MCP audit tool.
func (a *app) readAudit(f auditFlags) (audit.Log, []string, error) {
	q := audit.Query{Tool: f.tool, Caller: f.caller, Limit: f.limit}
	if f.limit < 0 {
		return audit.Log{}, nil, apperr.Usage("--limit must be 0 (all) or more")
	}
	if f.caller != "" && f.caller != "cli" && f.caller != "mcp" {
		return audit.Log{}, nil, apperr.Usage("--caller must be cli or mcp")
	}
	if f.since != "" {
		d, err := units.ParseDuration(f.since)
		if err != nil {
			return audit.Log{}, nil, apperr.Usage("--since: %s", err.Error())
		}
		q.Since = time.Now().Add(-d)
	}
	w := a.auditWriter()
	if w == nil {
		return audit.Log{}, nil, apperr.New(apperr.CodeInternal, "cannot find the audit log: %v", a.idErr)
	}
	log, err := audit.Read(w.Path(), q)
	if err != nil {
		return audit.Log{}, nil, err
	}
	var warnings []string
	if log.Damaged > 0 {
		warnings = append(warnings, fmt.Sprintf("%d damaged line(s) in the audit log skipped", log.Damaged))
	}
	return log, warnings, nil
}

// renderAudit shows times in loc (the local zone; tests pass UTC).
func renderAudit(r *output.Renderer, log audit.Log, loc *time.Location) {
	if len(log.Entries) == 0 {
		r.Note("no matching audit entries in %s", log.Path)
		return
	}
	rows := make([][]string, 0, len(log.Entries))
	for _, e := range log.Entries {
		action := e.Action
		if e.Target != "" {
			action += " " + displayTarget(e.Target)
		}
		user := e.User
		if e.Sudo {
			user += " (sudo)"
		}
		rows = append(rows, []string{
			e.Time.In(loc).Format("2006-01-02 15:04:05"), e.Caller, e.Tool, action, auditResult(r, e), user,
		})
	}
	r.Table(output.Table{Headers: []string{"Time", "Caller", "Tool", "Action", "Result", "User"}, Rows: rows})
	if len(log.Entries) < log.Matched {
		r.Note("showing the last %d of %d matching entries (--limit)", len(log.Entries), log.Matched)
	}
}

// auditResult colors the result and adds the error code, if any.
func auditResult(r *output.Renderer, e audit.Entry) string {
	text := e.Result
	if e.ErrorCode != "" {
		text += " (" + e.ErrorCode + ")"
	}
	switch e.Result {
	case "done", "ok":
		return r.Status(output.LevelOK, text)
	case "failed", "error":
		return r.Status(output.LevelBad, text)
	default:
		return r.Status(output.LevelDim, text)
	}
}
