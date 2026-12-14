package cli

import (
	"context"

	"github.com/shariffcc/toolwright/internal/config"
	"github.com/shariffcc/toolwright/internal/mcpserver"
)

// registerSSHTools adds the read-only ssh tool. It has no options: the
// check reads the user's ~/.ssh and the last 24 hours of sshd's log.
func registerSSHTools(srv *mcpserver.Server, t *app, _ config.Config, _ bool) {
	mcpserver.Add(srv, mcpserver.Spec{
		Name: "ssh",
		Description: "Check the user's ~/.ssh: keys (type, bits, SHA256 fingerprint, permissions, passphrase or not), " +
			"authorized_keys entries with options and duplicates, hosts in ~/.ssh/config, and failed SSH logins " +
			"of the last 24 hours by address and user. Fails when ~/.ssh or a private key has unsafe permissions. " +
			"Never returns key material.",
	}, func(ctx context.Context, _ struct{}) mcpserver.Outcome {
		rep, warnings, err := t.sshReport(ctx)
		if err == nil {
			err = sshCheckErr(rep)
		}
		return mcpserver.Outcome{Data: rep, Warnings: warnings, Err: err}
	})
}
