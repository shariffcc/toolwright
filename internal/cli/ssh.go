package cli

import (
	"context"
	"fmt"
	"os"
	"os/user"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/systemd"
	"github.com/shariffcc/toolwright/internal/tools/ssh"
)

// sshJournalReadable: root, or the process is in adm or systemd-journal.
// A variable so tests choose the answer (see logsJournalReadable).
var sshJournalReadable = systemd.CanReadSystemJournal

func newSSHCmd(a *app) *cobra.Command {
	return &cobra.Command{
		Use:   "ssh",
		Short: "Check SSH keys, permissions, authorized_keys, hosts and failed logins",
		Long: "Check ~/.ssh: each key's type, size, fingerprint, permissions and whether it\n" +
			"has a passphrase; authorized_keys entries and duplicates; the hosts in\n" +
			"~/.ssh/config; and failed SSH logins of the last 24 hours by address and user.\n" +
			"Exit 3 when ~/.ssh or a private key has unsafe permissions. Key material is\n" +
			"never shown. Read-only.",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			rep, warnings, err := a.sshReport(cmd.Context())
			if err != nil {
				return err
			}
			return a.emit(result{
				Data:     rep,
				Warnings: warnings,
				Err:      sshCheckErr(rep),
				Human:    func(r *output.Renderer) { renderSSH(r, rep, a.id.Home) },
			})
		},
	}
}

// sshReport is shared by `tw ssh` and the MCP ssh tool.
func (a *app) sshReport(ctx context.Context) (ssh.Report, []string, error) {
	if a.idErr != nil {
		return ssh.Report{}, nil, a.idErr
	}
	// Under sudo the keys belong to SUDO_USER (a.id.Home is their home).
	uid := os.Getuid()
	if a.id.SudoUser != "" {
		u, err := user.Lookup(a.id.SudoUser)
		if err != nil {
			return ssh.Report{}, nil, fmt.Errorf("looking up %s: %w", a.id.SudoUser, err)
		}
		if uid, err = strconv.Atoi(u.Uid); err != nil {
			return ssh.Report{}, nil, fmt.Errorf("uid of %s: %w", a.id.SudoUser, err)
		}
	}
	return ssh.Check(ctx, ssh.Deps{
		FS:              a.fs,
		Runner:          a.runner,
		Home:            a.id.Home,
		UID:             uid,
		JournalReadable: sshJournalReadable(),
		Journal:         a.systemd(systemd.Scope{}),
		Now:             time.Now,
	})
}

// sshCheckErr is the exit-3 rule, shared with the MCP ssh tool.
func sshCheckErr(rep ssh.Report) error {
	if rep.Unsafe > 0 {
		return apperr.New(apperr.CodeCheckFailed, "%d unsafe permission problem(s) in %s", rep.Unsafe, rep.Dir)
	}
	return nil
}

func renderSSH(r *output.Renderer, rep ssh.Report, home string) {
	dir := tildePath(home, rep.Dir)
	if !rep.Exists {
		r.Line("%s does not exist: no keys", dir)
	} else {
		state := r.Status(output.LevelOK, "ok")
		if rep.DirProblem != "" {
			state = r.Status(output.LevelBad, rep.DirProblem)
		}
		r.Title(fmt.Sprintf("%s  %s  %s", dir, rep.DirMode, state))
	}

	if len(rep.Keys) > 0 {
		r.Blank()
		rows := make([][]string, 0, len(rep.Keys))
		for _, k := range rep.Keys {
			name := tildePath(home, k.File)
			if k.Kind == ssh.KindPrivate && k.PublicFile == "" {
				name += " (no .pub)"
			}
			rows = append(rows, []string{
				name, dash(k.Type), zeroDash(k.Bits, fmt.Sprint(k.Bits)), dash(k.Fingerprint),
				sshPassphrase(r, k), sshMode(r, k), dash(k.Comment),
			})
		}
		r.Table(output.Table{Headers: []string{"Key", "Type", "Bits", "Fingerprint", "Passphrase", "Mode", "Comment"}, Rows: rows})
		for _, k := range rep.Keys {
			if k.Problem != "" {
				r.Line("%s", r.Status(output.LevelBad, tildePath(home, k.File)+": "+k.Problem))
			}
		}
	}

	if len(rep.AuthorizedKeys) > 0 {
		r.Blank()
		rows := make([][]string, 0, len(rep.AuthorizedKeys))
		for _, k := range rep.AuthorizedKeys {
			note := "-"
			if k.DuplicateOf > 0 {
				note = r.Status(output.LevelWarn, fmt.Sprintf("duplicate of line %d", k.DuplicateOf))
			}
			rows = append(rows, []string{
				fmt.Sprint(k.Line), k.Type, k.Fingerprint, dash(k.Comment),
				dash(shorten(strings.Join(k.Options, ","), 40)), note,
			})
		}
		r.Table(output.Table{Headers: []string{"Line", "Authorized key", "Fingerprint", "Comment", "Options", "Note"}, Rows: rows})
	}

	if len(rep.Hosts) > 0 {
		r.Blank()
		rows := make([][]string, 0, len(rep.Hosts))
		for _, h := range rep.Hosts {
			rows = append(rows, []string{
				strings.Join(h.Patterns, " "), dash(h.HostName), dash(h.User), dash(h.Port),
				dash(strings.Join(h.IdentityFiles, ", ")), dash(h.ProxyJump),
			})
		}
		r.Table(output.Table{Headers: []string{"Host", "HostName", "User", "Port", "Identity", "ProxyJump"}, Rows: rows})
	}

	r.Blank()
	renderSSHLogins(r, rep.FailedLogins)
}

func renderSSHLogins(r *output.Renderer, l ssh.Logins) {
	switch l.Status {
	case ssh.LoginsBlocked:
		r.Line("Failed logins (24h): %s: %s", r.Status(output.LevelWarn, "blocked"), l.Hint)
		return
	case ssh.LoginsUnavailable:
		r.Line("Failed logins (24h): unavailable") // the warning says why
		return
	}
	if l.Total == 0 {
		r.Line("Failed logins (24h, %s): %s", l.Source, r.Status(output.LevelOK, "none"))
		return
	}
	r.Line("Failed logins (24h, %s): %s", l.Source, r.Status(output.LevelWarn, fmt.Sprint(l.Total)))
	rows := make([][]string, 0, max(len(l.ByAddress), len(l.ByUser)))
	for i := range max(len(l.ByAddress), len(l.ByUser)) {
		row := []string{"", "", "", ""}
		if i < len(l.ByAddress) {
			row[0], row[1] = l.ByAddress[i].Name, fmt.Sprint(l.ByAddress[i].Count)
		}
		if i < len(l.ByUser) {
			row[2], row[3] = dash(l.ByUser[i].Name), fmt.Sprint(l.ByUser[i].Count)
		}
		rows = append(rows, row)
	}
	r.Table(output.Table{Headers: []string{"From address", "Failures", "User", "Failures"}, Rows: rows})
}

func sshPassphrase(r *output.Renderer, k ssh.Key) string {
	switch k.Passphrase {
	case ssh.PassphraseNo:
		return r.Status(output.LevelWarn, "no")
	case "":
		return "-" // a public key
	}
	return k.Passphrase
}

func sshMode(r *output.Renderer, k ssh.Key) string {
	if k.Problem != "" {
		return r.Status(output.LevelBad, k.Mode+" !")
	}
	return k.Mode
}
