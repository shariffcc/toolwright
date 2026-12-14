// Package ssh checks a user's SSH setup: the keys in ~/.ssh (type, size,
// fingerprint, permissions, passphrase), authorized_keys entries, the hosts
// in ~/.ssh/config, and failed SSH logins of the last 24 hours. Read-only.
//
// Key material is never printed, stored or put into a returned struct: a
// key is decoded only to compute its fingerprint, type and size.
package ssh

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/systemd"
)

// LoginWindow is how far back failed logins are counted.
const LoginWindow = 24 * time.Hour

// KeygenTimeout bounds each ssh-keygen call.
const KeygenTimeout = 5 * time.Second

// DefaultAuthLog is where rsyslog writes sshd's messages on Debian/Ubuntu.
const DefaultAuthLog = "/var/log/auth.log"

// maxKeyFile is the largest file in ~/.ssh that is looked at; keys are a
// few KiB, so anything bigger is something else.
const maxKeyFile = 1 << 20

// Passphrase states of a private key.
const (
	PassphraseYes     = "yes"
	PassphraseNo      = "no"
	PassphraseUnknown = "unknown"
)

// Key kinds.
const (
	KindPrivate = "private" // a private key (with its .pub, if there is one)
	KindPublic  = "public"  // a .pub file without its private key
)

// Journal is the part of systemd.Client the check uses.
type Journal interface {
	Journal(ctx context.Context, q systemd.JournalQuery) ([]systemd.Entry, error)
}

// Deps is how the check reaches the system. Paths are inputs, so tests run
// against a temp dir and never the real ~/.ssh.
type Deps struct {
	FS     platform.FS
	Runner platform.Runner // ssh-keygen
	Home   string          // whose ~/.ssh: under sudo, SUDO_USER's home
	UID    int             // who should own ~/.ssh and the keys
	// JournalReadable: root, or the process is in adm or systemd-journal.
	// Without it failed logins are shown as blocked.
	JournalReadable bool
	Journal         Journal
	AuthLog         string // "" = DefaultAuthLog
	Now             func() time.Time
	Location        *time.Location // for auth.log times without a zone; nil = Local
}

// Key is one key in ~/.ssh.
type Key struct {
	File        string `json:"file"`                  // the private key, or the .pub for a lone public key
	Kind        string `json:"kind"`                  // private or public
	PublicFile  string `json:"public_file,omitempty"` // the private key's .pub
	Type        string `json:"type,omitempty"`        // ED25519, RSA, ECDSA, ...
	Bits        int    `json:"bits,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	Comment     string `json:"comment,omitempty"`
	Mode        string `json:"mode"`                 // permissions, e.g. "0600"
	Passphrase  string `json:"passphrase,omitempty"` // private keys: yes, no or unknown
	Problem     string `json:"problem,omitempty"`    // unsafe permissions or owner
}

// Report is the result of `tw ssh`.
type Report struct {
	Dir            string          `json:"dir"`
	Exists         bool            `json:"exists"`
	DirMode        string          `json:"dir_mode,omitempty"`
	DirProblem     string          `json:"dir_problem,omitempty"`
	Keys           []Key           `json:"keys"`
	AuthorizedKeys []AuthorizedKey `json:"authorized_keys"`
	Duplicates     int             `json:"authorized_duplicates"`
	Hosts          []Host          `json:"hosts"`
	FailedLogins   Logins          `json:"failed_logins"`
	// Unsafe counts permission problems on ~/.ssh and private keys: the
	// command exits 3 when it is not 0.
	Unsafe int `json:"unsafe"`
}

// Check runs the whole check. Problems found are in the report; the error
// is only for failures that stop the check.
func Check(ctx context.Context, d Deps) (Report, []string, error) {
	dir := filepath.Join(d.Home, ".ssh")
	rep := Report{Dir: dir, Keys: []Key{}, AuthorizedKeys: []AuthorizedKey{}, Hosts: []Host{}}
	var warnings []string

	fi, err := d.FS.Stat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		// No ~/.ssh is a fact to report, not a failure.
	case err != nil:
		return rep, nil, fmt.Errorf("reading %s: %w", dir, err)
	case !fi.IsDir():
		return rep, nil, fmt.Errorf("%s is not a directory", dir)
	default:
		rep.Exists = true
		rep.DirMode = modeString(fi)
		rep.DirProblem = permProblem(fi, d.UID, "chmod 700 "+dir)
		if rep.DirProblem != "" {
			rep.Unsafe++
		}
		w, err := checkDir(ctx, d, &rep)
		if err != nil {
			return rep, nil, err
		}
		warnings = append(warnings, w...)
	}

	rep.FailedLogins = failedLogins(ctx, d)
	if rep.FailedLogins.Status == LoginsUnavailable {
		warnings = append(warnings, "failed logins skipped: "+rep.FailedLogins.Hint)
	}
	return rep, warnings, nil
}

// checkDir reads the keys, authorized_keys and config in ~/.ssh.
func checkDir(ctx context.Context, d Deps, rep *Report) ([]string, error) {
	entries, err := d.FS.ReadDir(rep.Dir)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", rep.Dir, err)
	}
	var warnings []string
	names := map[string]bool{}
	for _, e := range entries {
		names[e.Name()] = true
	}
	keygen := d.Runner != nil
	if keygen {
		if _, err := d.Runner.LookPath("ssh-keygen"); err != nil {
			keygen = false
			warnings = append(warnings, "ssh-keygen is not installed: passphrases not checked")
		}
	}

	for _, e := range entries {
		name := e.Name()
		path := filepath.Join(rep.Dir, name)
		if !e.Type().IsRegular() && e.Type()&fs.ModeSymlink == 0 {
			continue // directories, sockets (ControlPath), ...
		}
		fi, err := d.FS.Stat(path)
		if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxKeyFile {
			continue
		}
		switch {
		case name == "authorized_keys":
			w := readAuthorizedKeys(d, path, fi, rep)
			warnings = append(warnings, w...)
		case strings.HasSuffix(name, ".pub"):
			if names[strings.TrimSuffix(name, ".pub")] {
				continue // shown with its private key
			}
			k := Key{File: path, Kind: KindPublic, Mode: modeString(fi)}
			if data, err := d.FS.ReadFile(path); err == nil {
				if info, comment, err := ParsePublicKey(firstLine(string(data))); err == nil {
					k.Type, k.Bits, k.Fingerprint, k.Comment = info.Type, info.Bits, info.Fingerprint, comment
				} else {
					continue // a .pub that is not a key (e.g. an empty file)
				}
			}
			rep.Keys = append(rep.Keys, k)
		default:
			k, ok := privateKey(ctx, d, path, fi, names[name+".pub"], keygen)
			if !ok {
				continue
			}
			if k.Problem != "" {
				rep.Unsafe++
			}
			if k.Passphrase == PassphraseNo {
				warnings = append(warnings, fmt.Sprintf("%s has no passphrase", path))
			}
			rep.Keys = append(rep.Keys, k)
		}
	}
	for _, k := range rep.Keys {
		if w := weakKey(k.Type, k.Bits); w != "" {
			warnings = append(warnings, fmt.Sprintf("%s: %s", k.File, w))
		}
	}
	rep.Hosts = ParseConfig(d.FS, rep.Dir, filepath.Join(rep.Dir, "config"))
	return warnings, nil
}

// privateKey describes a private key file; ok is false when path is not one.
func privateKey(ctx context.Context, d Deps, path string, fi fs.FileInfo, hasPub, keygen bool) (Key, bool) {
	data, err := d.FS.ReadFile(path)
	if err != nil {
		return Key{}, false
	}
	kind := privateKeyKind(data)
	if kind == "" {
		return Key{}, false
	}
	k := Key{File: path, Kind: KindPrivate, Mode: modeString(fi), Passphrase: PassphraseUnknown}
	k.Problem = permProblem(fi, d.UID, "chmod 600 "+path)
	switch {
	case hasPub:
		k.PublicFile = path + ".pub"
		if pub, err := d.FS.ReadFile(k.PublicFile); err == nil {
			if info, comment, err := ParsePublicKey(firstLine(string(pub))); err == nil {
				k.Type, k.Bits, k.Fingerprint, k.Comment = info.Type, info.Bits, info.Fingerprint, comment
			}
		}
	case kind == "openssh":
		if info, ok := openSSHPublic(data); ok {
			k.Type, k.Bits, k.Fingerprint = info.Type, info.Bits, info.Fingerprint
		}
	case kind != "pkcs8":
		k.Type = kind // PEM: the type is in the header; size and fingerprint are encrypted or need decoding
	}
	clear(data) // drop the key from memory as soon as possible

	// ssh-keygen refuses a key that others can read ("UNPROTECTED PRIVATE
	// KEY FILE"), which would look like a passphrase: unknown then.
	if keygen && k.Problem == "" {
		k.Passphrase = passphrase(ctx, d.Runner, path)
	}
	return k, true
}

// passphrase asks ssh-keygen to derive the public key with an empty
// passphrase: exit 0 means the key has none. The command's output (the
// public key) is discarded. Detach gives it no terminal, so it can never
// prompt and wait.
func passphrase(ctx context.Context, r platform.Runner, path string) string {
	ctx, cancel := context.WithTimeout(ctx, KeygenTimeout)
	defer cancel()
	_, err := r.Output(ctx, platform.Cmd{
		Name:   "ssh-keygen",
		Args:   []string{"-y", "-P", "", "-f", path},
		Env:    []string{"LC_ALL=C"},
		Detach: true,
	})
	if err == nil {
		return PassphraseNo
	}
	if ctx.Err() != nil {
		return PassphraseUnknown
	}
	// Only ssh-keygen's own words for a wrong passphrase mean "has one";
	// anything else (bad permissions, an unknown format, a libcrypto
	// error) says nothing about it.
	var ce *platform.CmdError
	if errors.As(err, &ce) && strings.Contains(strings.ToLower(ce.Stderr), "incorrect passphrase") {
		return PassphraseYes
	}
	return PassphraseUnknown
}

// readAuthorizedKeys fills rep from ~/.ssh/authorized_keys.
func readAuthorizedKeys(d Deps, path string, fi fs.FileInfo, rep *Report) []string {
	data, err := d.FS.ReadFile(path)
	if err != nil {
		return []string{fmt.Sprintf("reading %s: %v", path, err)}
	}
	keys, bad := ParseAuthorizedKeys(string(data))
	rep.AuthorizedKeys = append(rep.AuthorizedKeys, keys...)
	var warnings []string
	for _, k := range keys {
		if k.DuplicateOf > 0 {
			rep.Duplicates++
			warnings = append(warnings, fmt.Sprintf("authorized_keys line %d repeats the key on line %d", k.Line, k.DuplicateOf))
		}
	}
	for _, n := range bad {
		warnings = append(warnings, fmt.Sprintf("authorized_keys line %d is not a key (sshd ignores it)", n))
	}
	// sshd's StrictModes ignores a file someone else owns or others can
	// write to.
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int64(st.Uid) != int64(d.UID) && st.Uid != 0 {
		warnings = append(warnings, fmt.Sprintf("%s is owned by uid %d, not %d: sshd ignores it (chown it to the user)", path, st.Uid, d.UID))
	}
	if fi.Mode().Perm()&0o022 != 0 {
		warnings = append(warnings, fmt.Sprintf("%s is writable by group/others: sshd ignores it (chmod 600 %s)", path, path))
	}
	return warnings
}

// permProblem describes unsafe permissions: readable, writable or usable
// by group or others, or owned by someone else.
func permProblem(fi fs.FileInfo, uid int, fix string) string {
	var problems []string
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int64(st.Uid) != int64(uid) {
		problems = append(problems, fmt.Sprintf("owned by uid %d, not %d", st.Uid, uid))
	}
	if fi.Mode().Perm()&0o077 != 0 {
		problems = append(problems, "group/others have access ("+fix+")")
	}
	return strings.Join(problems, "; ")
}

// weakKey flags key types and sizes current OpenSSH rejects or warns about.
func weakKey(typ string, bits int) string {
	switch {
	case strings.HasPrefix(typ, "DSA"):
		return "DSA keys are disabled in current OpenSSH; replace it (ssh-keygen -t ed25519)"
	case strings.HasPrefix(typ, "RSA") && bits > 0 && bits < 2048:
		return fmt.Sprintf("RSA key of %d bits is weak; use 3072+ or ed25519", bits)
	}
	return ""
}

func modeString(fi fs.FileInfo) string { return fmt.Sprintf("%04o", fi.Mode().Perm()) }

func firstLine(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			return l
		}
	}
	return ""
}

// failedLogins counts failed SSH logins of the last LoginWindow: from the
// journal by syslog identifier, or /var/log/auth.log without systemd.
func failedLogins(ctx context.Context, d Deps) Logins {
	now := time.Now
	if d.Now != nil {
		now = d.Now
	}
	since := now().Add(-LoginWindow)
	l := Logins{Status: LoginsOK, Since: since, ByAddress: []Count{}, ByUser: []Count{}}
	if !d.JournalReadable {
		// journalctl would exit 0 and show only our own entries (none).
		l.Status = LoginsBlocked
		l.Hint = "reading sshd's log needs root or the adm or systemd-journal group: run with sudo, " +
			"or `sudo usermod -aG adm $USER` and log in again"
		return l
	}

	var fails []Failure
	var journalErr error
	if d.Journal != nil {
		// By identifier, not unit: ssh.service, ssh.socket and OpenSSH 9.8's
		// sshd-session all log as one of these two.
		var entries []systemd.Entry
		entries, journalErr = d.Journal.Journal(ctx, systemd.JournalQuery{
			Identifiers: []string{"sshd", "sshd-session"},
			Since:       "-" + fmt.Sprint(int(LoginWindow.Seconds())) + "s",
		})
		if journalErr == nil {
			l.Source = "journal"
			for _, e := range entries {
				if e.Time.Before(since) {
					continue
				}
				if f, ok := ParseFailure(e.Message); ok {
					f.PID = e.PID
					fails = append(fails, f)
				}
			}
		}
	}
	if d.Journal == nil || journalErr != nil {
		path := d.AuthLog
		if path == "" {
			path = DefaultAuthLog
		}
		data, err := d.FS.ReadFile(path)
		switch {
		case errors.Is(err, fs.ErrPermission):
			l.Status = LoginsBlocked
			l.Hint = path + " is readable by root and the adm group: run with sudo, or `sudo usermod -aG adm $USER` and log in again"
			return l
		case err != nil:
			l.Status = LoginsUnavailable
			l.Hint = "no systemd journal and no " + path
			if journalErr != nil && !systemd.IsUnavailable(journalErr) {
				l.Hint = "reading the journal: " + journalErr.Error() + "; and no " + path
			}
			return l
		}
		loc := d.Location
		if loc == nil {
			loc = time.Local
		}
		l.Source = path
		fails = ParseAuthLog(string(data), since, now(), loc)
	}
	l.Total, l.ByAddress, l.ByUser = CountFailures(fails)
	return l
}
