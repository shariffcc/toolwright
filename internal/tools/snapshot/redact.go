package snapshot

import (
	"regexp"

	"github.com/shariffcc/toolwright/internal/redact"
)

// Cron commands are stored, and as root they come from other users'
// crontabs (mode 0600), which often carry credentials:
//
//	PGPASSWORD=s3cret pg_dump ...    mysql -ps3cret ...
//	curl -u me:s3cret ...            curl -H "Authorization: Bearer ..."
//	backup --token=abc ...           https://user:pw@host/?key=...
//
// RedactCommand masks those values before a snapshot is written, so
// neither the file (handed to the sudo user) nor the MCP diff shows them.
// Like internal/redact, it is best-effort.
const (
	value  = `("[^"]*"|'[^']*'|[^\s;&|]*)`
	assign = `[A-Za-z_][A-Za-z0-9_]*=` + value
)

var (
	// envAssigns is a run of NAME=value assignments at the start of a
	// command: at the start of the line, after ; & | ( or after `env` or
	// `export` ("A=1 B='x y' cmd"). oneAssign is one of them.
	envAssigns = regexp.MustCompile(`(^\s*|[;&|(]\s*|\b(?:env|export)\s+)(` + assign + `(?:\s+` + assign + `)*)`)
	oneAssign  = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_]*=)` + value)
	// mysqlPass is the -pPASSWORD (attached) of the mysql and mariadb
	// tools. Only for them: find -print or ssh -p22 are not passwords.
	mysqlPass = regexp.MustCompile(`(\b(?:mysql|mysqldump|mysqladmin|mysqlimport|mariadb|mariadb-dump|mariadb-admin)\b[^;&|]*?\s-p)(\S+)`)
	// userPass is curl/wget's -u user:password; the user name stays.
	userPass = regexp.MustCompile(`(\s(?:-u|--user)[\s=]+["']?[^\s:"']+:)("[^"]*"|'[^']*'|[^\s"']+)`)
	// namedSecret is a value after a secret-looking name: token=, api_key:,
	// --client-secret=, X-Api-Key: ...
	namedSecret = regexp.MustCompile(`(?i)([\w.-]*(?:key|token|secret|passw(?:or)?d|pwd)[\w.-]*\s*[=:]\s*)("[^"]*"|'[^']*'|[^\s"'&;]+)`)
)

// RedactCommand masks credentials in a command line.
func RedactCommand(cmd string) string {
	cmd = envAssigns.ReplaceAllStringFunc(cmd, func(run string) string {
		return oneAssign.ReplaceAllString(run, "${1}"+redact.Mask)
	})
	cmd = mysqlPass.ReplaceAllString(cmd, "${1}"+redact.Mask)
	cmd = userPass.ReplaceAllString(cmd, "${1}"+redact.Mask)
	cmd = namedSecret.ReplaceAllString(cmd, "${1}"+redact.Mask)
	return redact.String(cmd)
}
