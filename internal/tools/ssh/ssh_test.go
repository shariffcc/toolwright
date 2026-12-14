package ssh

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/platform/platformtest"
	"github.com/shariffcc/toolwright/internal/systemd"
	"github.com/shariffcc/toolwright/internal/testutil"
)

// Public keys made with ssh-keygen; the fingerprints are what
// `ssh-keygen -l -f` printed for them.
const (
	edPub  = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFOGG2Octh7EKZTTZee9HWxkz0j9o4fcl5MSb4ou1T68 test@box"
	rsaPub = "ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAAAgQC+VeC4jrZn8KdE+IU+WXhUDlpWvg3J8ICi1zzwopKnxupQ9Kdx3eTyrtAz5yjJe53RHyr5n5xxDVG+DjSMcwavAplj3mcL1DicpYPYU5Mn2c83hRXsTRVHG764AhShTswTOD1fxcRAwiTDq5mcX4gq1K0l+cee8wFMX5tk99s3yQ== rsa@box"
	ecPub  = "ecdsa-sha2-nistp384 AAAAE2VjZHNhLXNoYTItbmlzdHAzODQAAAAIbmlzdHAzODQAAABhBIybgiyo8FkWGn3SxwG7tAC6cl90ju2a2MVDh19K87g2SUwDPLTXuROqmlcpMSexn59GRvwRdRGM8qTvfqSZuit7KSUIEHGrLS8+budOJwfwp43ELQofGBOKqXCztHkvSA== ec@box"
)

func TestParsePublicKey(t *testing.T) {
	tests := []struct {
		line, typ, fp, comment string
		bits                   int
	}{
		{edPub, "ED25519", "SHA256:P13GnfitFVbYr2UrDuL71MnY2yWN+8pay1tCN9rqSpE", "test@box", 256},
		{rsaPub, "RSA", "SHA256:qsJfL4DUpZRMjdvmKbH307+Vg6QIKpNivRYw0urPq/0", "rsa@box", 1024},
		{ecPub, "ECDSA", "SHA256:lKYVZ8kNpl0ZF4QJZ7HNFr3VOtDqT3K6QhtbkjItYjs", "ec@box", 384},
		{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFOGG2Octh7EKZTTZee9HWxkz0j9o4fcl5MSb4ou1T68", "ED25519", "SHA256:P13GnfitFVbYr2UrDuL71MnY2yWN+8pay1tCN9rqSpE", "", 256},
	}
	for _, tt := range tests {
		t.Run(tt.typ, func(t *testing.T) {
			info, comment, err := ParsePublicKey(tt.line)
			require.NoError(t, err)
			assert.Equal(t, tt.typ, info.Type)
			assert.Equal(t, tt.bits, info.Bits)
			assert.Equal(t, tt.fp, info.Fingerprint)
			assert.Equal(t, tt.comment, comment)
		})
	}
	for _, bad := range []string{"", "ssh-ed25519", "not-a-type AAAA", "ssh-ed25519 !!notbase64!!", "ssh-rsa AAAA"} {
		_, _, err := ParsePublicKey(bad)
		assert.Error(t, err, bad)
	}
}

func TestParseAuthorizedKeys(t *testing.T) {
	edKey := strings.TrimSuffix(edPub, " test@box")
	data := strings.Join([]string{
		"# managed by hand",
		edPub,
		"",
		`from="10.0.0.0/8,192.168.1.5",command="/usr/bin/backup --to \"a, b\"",no-pty ` + rsaPub,
		"restrict\t" + ecPub,
		"garbage line",
		edKey + " copy@laptop",
	}, "\n")
	keys, bad := ParseAuthorizedKeys(data)
	require.Len(t, keys, 4)
	assert.Equal(t, []int{6}, bad)

	assert.Equal(t, AuthorizedKey{Line: 2, Type: "ED25519", Bits: 256, Fingerprint: "SHA256:P13GnfitFVbYr2UrDuL71MnY2yWN+8pay1tCN9rqSpE", Comment: "test@box"}, keys[0])
	assert.Equal(t, []string{`from="10.0.0.0/8,192.168.1.5"`, `command="/usr/bin/backup --to \"a, b\""`, "no-pty"}, keys[1].Options)
	assert.Equal(t, "RSA", keys[1].Type)
	assert.Equal(t, "rsa@box", keys[1].Comment)
	assert.Equal(t, []string{"restrict"}, keys[2].Options)
	assert.Equal(t, "ECDSA", keys[2].Type)
	assert.Equal(t, 2, keys[3].DuplicateOf, "same key as line 2, other comment")
	assert.Equal(t, "copy@laptop", keys[3].Comment)
}

func TestParseConfig(t *testing.T) {
	dir := t.TempDir()
	sshDir := filepath.Join(dir, ".ssh")
	require.NoError(t, os.MkdirAll(filepath.Join(sshDir, "config.d"), 0o700))
	write(t, filepath.Join(sshDir, "config"), `# comment
Include config.d/*.conf
Host web web.example.com
    HostName 203.0.113.10
    User deploy
    Port 2222
    IdentityFile ~/.ssh/id_web
    IdentityFile ~/.ssh/id_backup
    User ignored-second-value

Match host *.internal exec "true"
    User nobody

Host=bastion
  HostName = bastion.example.com
  ProxyJump "jump host"
Host *
  ServerAliveInterval 30
Include config
`)
	write(t, filepath.Join(sshDir, "config.d", "a.conf"), "Host db\n  HostName 10.0.0.7\n")
	write(t, filepath.Join(sshDir, "config.d", "skip.txt"), "Host nope\n")

	hosts := ParseConfig(platform.OSFS{}, sshDir, filepath.Join(sshDir, "config"))
	require.Len(t, hosts, 4)
	assert.Equal(t, []string{"db"}, hosts[0].Patterns)
	assert.Equal(t, "10.0.0.7", hosts[0].HostName)
	assert.Equal(t, filepath.Join(sshDir, "config.d", "a.conf"), hosts[0].File)

	web := hosts[1]
	assert.Equal(t, []string{"web", "web.example.com"}, web.Patterns)
	assert.Equal(t, "203.0.113.10", web.HostName)
	assert.Equal(t, "deploy", web.User, "first value wins")
	assert.Equal(t, "2222", web.Port)
	assert.Equal(t, []string{"~/.ssh/id_web", "~/.ssh/id_backup"}, web.IdentityFiles)
	assert.Equal(t, 3, web.Line)

	assert.Equal(t, []string{"bastion"}, hosts[2].Patterns)
	assert.Equal(t, "bastion.example.com", hosts[2].HostName)
	assert.Equal(t, "jump host", hosts[2].ProxyJump)
	assert.Equal(t, []string{"*"}, hosts[3].Patterns)

	assert.Empty(t, ParseConfig(platform.OSFS{}, sshDir, filepath.Join(sshDir, "missing")))
}

func TestParseFailure(t *testing.T) {
	tests := []struct {
		msg  string
		want Failure
		ok   bool
	}{
		{"Failed password for tester from 127.0.0.1 port 41408 ssh2", Failure{User: "tester", Address: "127.0.0.1"}, true},
		{"Failed password for invalid user nosuchuser from 127.0.0.1 port 43670 ssh2", Failure{User: "nosuchuser", Address: "127.0.0.1"}, true},
		{"Failed publickey for root from 2001:db8::1 port 22 ssh2: ED25519 SHA256:abc", Failure{User: "root", Address: "2001:db8::1"}, true},
		{"Invalid user admin from 198.51.100.7 port 50022", Failure{User: "admin", Address: "198.51.100.7", Invalid: true}, true},
		{"Invalid user  from 198.51.100.7 port 50022", Failure{User: "", Address: "198.51.100.7", Invalid: true}, true},
		{"Invalid user nosuchuser from 127.0.0.1 port 43670 [preauth]", Failure{User: "nosuchuser", Address: "127.0.0.1", Invalid: true}, true},
		// The user name is the attacker's: it cannot move the count to another address.
		{"Invalid user x from 6.6.6.6 from 1.2.3.4 port 22", Failure{User: "x from 6.6.6.6", Address: "1.2.3.4", Invalid: true}, true},
		{"Invalid user x from 6.6.6.6 port 1 from 1.2.3.4 port 22", Failure{User: "x from 6.6.6.6 port 1", Address: "1.2.3.4", Invalid: true}, true},
		{"Failed password for invalid user x from 6.6.6.6 port 1 ssh2 from 1.2.3.4 port 22 ssh2", Failure{User: "x from 6.6.6.6 port 1 ssh2", Address: "1.2.3.4"}, true},
		{"Failed password for invalid user john smith from 1.2.3.4 port 22 ssh2", Failure{User: "john smith", Address: "1.2.3.4"}, true},
		{"Invalid user john smith from 1.2.3.4 port 22", Failure{User: "john smith", Address: "1.2.3.4", Invalid: true}, true},
		{"Invalid user x from 6.6.6.6", Failure{}, false}, // not what sshd writes: no port
		{"Failed none for x from 1.2.3.4 port 22 ssh2", Failure{}, false},
		{"Accepted publickey for tester from 127.0.0.1 port 5 ssh2", Failure{}, false},
		{"Connection closed by authenticating user tester 127.0.0.1 port 52180 [preauth]", Failure{}, false},
		{"pam_unix(sshd:auth): authentication failure; logname= uid=0", Failure{}, false},
	}
	for _, tt := range tests {
		got, ok := ParseFailure(tt.msg)
		assert.Equal(t, tt.ok, ok, tt.msg)
		assert.Equal(t, tt.want, got, tt.msg)
	}
}

// The fixtures hold one wrong password for tester and one attempt for an
// unknown user, which sshd logs twice ("Invalid user" + "Failed password
// for invalid user"): two failures.
func TestCountFailuresFromJournalFixtures(t *testing.T) {
	for _, img := range testutil.FixtureImages {
		t.Run(img, func(t *testing.T) {
			entries := systemd.ParseJournalJSON(testutil.Fixture(t, "ssh/"+img+"/sshd-journal-json.json"))
			require.NotEmpty(t, entries)
			var fails []Failure
			for _, e := range entries {
				if f, ok := ParseFailure(e.Message); ok {
					f.PID = e.PID
					fails = append(fails, f)
				}
			}
			total, byAddr, byUser := CountFailures(fails)
			assert.Equal(t, 2, total)
			assert.Equal(t, []Count{{"127.0.0.1", 2}}, byAddr)
			assert.Equal(t, []Count{{"nosuchuser", 1}, {"tester", 1}}, byUser)
		})
	}
}

func TestCountFailuresWithoutPID(t *testing.T) {
	total, _, byUser := CountFailures([]Failure{
		{User: "a", Address: "x", Invalid: true},
		{User: "a", Address: "x"},
		{PID: 7, User: "b", Address: "y"},
		{PID: 7, User: "b", Address: "y"}, // two wrong passwords in one connection
	})
	assert.Equal(t, 4, total, "without a PID nothing can be paired, so every line counts")
	assert.Equal(t, []Count{{"a", 2}, {"b", 2}}, byUser)
}

func TestParseAuthLog(t *testing.T) {
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	since := now.Add(-LoginWindow)
	// Hand-written, in the two formats rsyslog uses (no auth.log fixture:
	// the capture images have no rsyslog).
	data := strings.Join([]string{
		"Dec 31 23:00:00 box sshd[10]: Failed password for old from 192.0.2.1 port 1 ssh2", // last year, too old
		"Jan  2 01:00:00 box sshd[11]: Invalid user bob from 192.0.2.2 port 2",
		"Jan  2 01:00:02 box sshd[11]: Failed password for invalid user bob from 192.0.2.2 port 2 ssh2",
		"Jan  2 02:00:00 box sshd[12]: Accepted publickey for me from 192.0.2.3 port 3 ssh2",
		"Jan  2 03:00:00 box CRON[13]: Failed password for nobody from 192.0.2.4 port 4", // not sshd
		"2026-01-02T10:00:00.123456+00:00 box sshd-session[14]: Failed password for root from 2001:db8::9 port 5 ssh2",
		"2026-01-02T10:00:01+0000 box sshd[15]: Invalid user admin from 192.0.2.5 port 6",
		"garbage",
		"",
	}, "\n")
	fails := ParseAuthLog(data, since, now, time.UTC)
	total, byAddr, byUser := CountFailures(fails)
	assert.Equal(t, 3, total)
	assert.Equal(t, []Count{{"192.0.2.2", 1}, {"192.0.2.5", 1}, {"2001:db8::9", 1}}, byAddr)
	assert.Equal(t, []Count{{"admin", 1}, {"bob", 1}, {"root", 1}}, byUser)
	assert.Equal(t, 11, fails[0].PID)
}

func TestSyslogTimeYear(t *testing.T) {
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	got, rest, ok := syslogTime("Dec 31 23:00:00 box x", now, time.UTC)
	require.True(t, ok)
	assert.Equal(t, time.Date(2025, 12, 31, 23, 0, 0, 0, time.UTC), got)
	assert.Equal(t, "box x", rest)
	got, _, ok = syslogTime("Jan  2 11:00:00 box x", now, time.UTC)
	require.True(t, ok)
	assert.Equal(t, 2026, got.Year())
}

// --- Check against a temp ~/.ssh ---

func write(t *testing.T, path, data string) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, []byte(data), 0o600))
}

func wire(b []byte) []byte {
	return append(binary.BigEndian.AppendUint32(nil, uint32(len(b))), b...) //nolint:gosec // test data is small
}

// newKey returns a fresh ed25519 public key blob and its .pub line.
func newKey(t *testing.T, comment string) (blob []byte, line string) {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	blob = append(wire([]byte("ssh-ed25519")), wire(pub)...)
	return blob, "ssh-ed25519 " + base64.StdEncoding.EncodeToString(blob) + " " + comment
}

// privateHeader is split so secret scanners do not flag this test file.
const privateHeader = "-----BEGIN OPENSSH " + "PRIVATE KEY-----"

// openSSHPrivate builds a file in the OpenSSH private key format around a
// public key. The "private" section is filler: only the header is parsed.
func openSSHPrivate(pubBlob []byte, filler string) string {
	raw := []byte("openssh-key-v1\x00")
	raw = append(raw, wire([]byte("none"))...)
	raw = append(raw, wire([]byte("none"))...)
	raw = append(raw, wire(nil)...)
	raw = binary.BigEndian.AppendUint32(raw, 1)
	raw = append(raw, wire(pubBlob)...)
	raw = append(raw, wire([]byte(filler))...)
	return privateHeader + "\n" + base64.StdEncoding.EncodeToString(raw) + "\n-----END OPENSSH PRIVATE KEY-----\n"
}

type fakeJournal struct {
	entries []systemd.Entry
	err     error
	queries []systemd.JournalQuery
}

func (f *fakeJournal) Journal(_ context.Context, q systemd.JournalQuery) ([]systemd.Entry, error) {
	f.queries = append(f.queries, q)
	return f.entries, f.err
}

func TestCheckHome(t *testing.T) {
	home := t.TempDir() // /tmp honors chmod; the repo's filesystem does not
	sshDir := filepath.Join(home, ".ssh")
	require.NoError(t, os.Mkdir(sshDir, 0o700))

	edBlob, edLine := newKey(t, "me@laptop")
	orphanBlob, _ := newKey(t, "")
	write(t, filepath.Join(sshDir, "id_ed25519"), openSSHPrivate(edBlob, "SECRET-FILLER"))
	write(t, filepath.Join(sshDir, "id_ed25519.pub"), edLine+"\n")
	write(t, filepath.Join(sshDir, "deploy"), openSSHPrivate(orphanBlob, "SECRET-FILLER"))
	require.NoError(t, os.Chmod(filepath.Join(sshDir, "deploy"), 0o644)) // unsafe
	write(t, filepath.Join(sshDir, "old_rsa"), "-----BEGIN RSA "+"PRIVATE KEY-----\nPEMBODYSECRET\n-----END RSA PRIVATE KEY-----\n")
	write(t, filepath.Join(sshDir, "github.pub"), rsaPub+"\n")
	write(t, filepath.Join(sshDir, "authorized_keys"), edLine+"\n"+edLine+"\n")
	write(t, filepath.Join(sshDir, "known_hosts"), "github.com ssh-ed25519 AAAA\n")
	write(t, filepath.Join(sshDir, "config"), "Host gh\n  HostName github.com\n")

	edPath, oldPath := filepath.Join(sshDir, "id_ed25519"), filepath.Join(sshDir, "old_rsa")
	runner := &platformtest.FakeRunner{
		Installed: map[string]bool{"ssh-keygen": true},
		Responses: map[string]platformtest.Response{
			"ssh-keygen -y -P  -f " + edPath:  {Stdout: edLine, ExitCode: 0},
			"ssh-keygen -y -P  -f " + oldPath: {ExitCode: 255, Stderr: `Load key "old_rsa": incorrect passphrase supplied to decrypt private key`},
		},
	}
	now := time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)
	journal := &fakeJournal{entries: systemd.ParseJournalJSON(testutil.Fixture(t, "ssh/debian-12/sshd-journal-json.json"))}
	rep, warnings, err := Check(context.Background(), Deps{
		FS: platform.OSFS{}, Runner: runner, Home: home, UID: os.Getuid(),
		JournalReadable: true, Journal: journal, Now: func() time.Time { return now },
	})
	require.NoError(t, err)

	assert.True(t, rep.Exists)
	assert.Equal(t, "0700", rep.DirMode)
	assert.Empty(t, rep.DirProblem)
	assert.Equal(t, 1, rep.Unsafe)
	byName := map[string]Key{}
	for _, k := range rep.Keys {
		byName[filepath.Base(k.File)] = k
	}
	require.Len(t, byName, 4, "%+v", rep.Keys)

	ed := byName["id_ed25519"]
	assert.Equal(t, KindPrivate, ed.Kind)
	assert.Equal(t, "ED25519", ed.Type)
	assert.Equal(t, "me@laptop", ed.Comment)
	assert.Equal(t, PassphraseNo, ed.Passphrase)
	assert.Equal(t, edPath+".pub", ed.PublicFile)
	assert.Equal(t, "0600", ed.Mode)

	deploy := byName["deploy"]
	assert.Equal(t, "ED25519", deploy.Type, "read from the OpenSSH header")
	assert.NotEmpty(t, deploy.Fingerprint)
	assert.Contains(t, deploy.Problem, "group/others")
	assert.Equal(t, PassphraseUnknown, deploy.Passphrase, "ssh-keygen refuses unsafe keys: not asked")

	assert.Equal(t, "RSA", byName["old_rsa"].Type)
	assert.Equal(t, PassphraseYes, byName["old_rsa"].Passphrase)
	assert.Equal(t, KindPublic, byName["github.pub"].Kind)
	assert.Equal(t, 1024, byName["github.pub"].Bits)

	require.Len(t, rep.AuthorizedKeys, 2)
	assert.Equal(t, 1, rep.Duplicates)
	require.Len(t, rep.Hosts, 1)
	assert.Equal(t, "github.com", rep.Hosts[0].HostName)

	assert.Contains(t, strings.Join(warnings, "\n"), "id_ed25519 has no passphrase")
	assert.Contains(t, strings.Join(warnings, "\n"), "line 2 repeats the key on line 1")
	assert.Contains(t, strings.Join(warnings, "\n"), "RSA key of 1024 bits is weak")

	// Only the passphrase probes ran, detached so they cannot prompt.
	for _, c := range runner.Cmds() {
		assert.Equal(t, "ssh-keygen", c.Name)
		assert.True(t, c.Detach)
	}
	assert.Len(t, runner.Cmds(), 2)

	assert.Equal(t, LoginsOK, rep.FailedLogins.Status)
	assert.Equal(t, "journal", rep.FailedLogins.Source)
	assert.Equal(t, 2, rep.FailedLogins.Total)
	assert.Equal(t, []string{"sshd", "sshd-session"}, journal.queries[0].Identifiers)

	// No key material in what gets emitted: not the public key bodies,
	// not the private key files.
	out, err := json.Marshal(rep)
	require.NoError(t, err)
	for _, secret := range []string{
		base64.StdEncoding.EncodeToString(edBlob), base64.StdEncoding.EncodeToString(orphanBlob),
		strings.Fields(rsaPub)[1], "SECRET-FILLER", "PEMBODYSECRET",
	} {
		assert.NotContains(t, string(out), secret)
	}
}

func TestCheckUnsafeDirAndOwner(t *testing.T) {
	home := t.TempDir()
	sshDir := filepath.Join(home, ".ssh")
	require.NoError(t, os.Mkdir(sshDir, 0o755))
	require.NoError(t, os.Chmod(sshDir, 0o755)) // umask may have cut it
	rep, _, err := Check(context.Background(), Deps{FS: platform.OSFS{}, Home: home, UID: os.Getuid() + 1})
	require.NoError(t, err)
	assert.Equal(t, "0755", rep.DirMode)
	assert.Contains(t, rep.DirProblem, "group/others")
	assert.Contains(t, rep.DirProblem, "owned by uid")
	assert.Equal(t, 1, rep.Unsafe)
	assert.Equal(t, LoginsBlocked, rep.FailedLogins.Status)
	assert.Contains(t, rep.FailedLogins.Hint, "adm")
}

func TestCheckWithoutSSHDir(t *testing.T) {
	rep, _, err := Check(context.Background(), Deps{FS: platform.OSFS{}, Home: t.TempDir(), JournalReadable: true,
		Journal: &fakeJournal{err: systemd.ErrUnavailable}, AuthLog: filepath.Join(t.TempDir(), "auth.log")})
	require.NoError(t, err)
	assert.False(t, rep.Exists)
	assert.Equal(t, 0, rep.Unsafe)
	assert.Equal(t, LoginsUnavailable, rep.FailedLogins.Status)
}

func TestFailedLoginsFallBackToAuthLog(t *testing.T) {
	authLog := filepath.Join(t.TempDir(), "auth.log")
	write(t, authLog, "Dec 13 13:00:00 box sshd[5]: Failed password for root from 192.0.2.9 port 1 ssh2\n")
	now := time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)
	l := failedLogins(context.Background(), Deps{
		FS: platform.OSFS{}, JournalReadable: true, Journal: &fakeJournal{err: systemd.ErrUnavailable},
		AuthLog: authLog, Now: func() time.Time { return now }, Location: time.UTC,
	})
	assert.Equal(t, LoginsOK, l.Status)
	assert.Equal(t, authLog, l.Source)
	assert.Equal(t, 1, l.Total)
	assert.Equal(t, []Count{{"root", 1}}, l.ByUser)

	// An auth.log only root and adm can read: blocked, with the fix.
	require.NoError(t, os.Chmod(authLog, 0o000))
	if _, err := os.ReadFile(authLog); err == nil {
		t.Skip("running as root: every file is readable")
	}
	l = failedLogins(context.Background(), Deps{FS: platform.OSFS{}, JournalReadable: true,
		Journal: &fakeJournal{err: systemd.ErrUnavailable}, AuthLog: authLog})
	assert.Equal(t, LoginsBlocked, l.Status)
	assert.Contains(t, l.Hint, "adm")
}

func TestPassphraseProbe(t *testing.T) {
	path := "/home/u/.ssh/id"
	key := "ssh-keygen -y -P  -f " + path
	for _, tt := range []struct {
		resp platformtest.Response
		want string
	}{
		{platformtest.Response{Stdout: "ssh-ed25519 AAAA"}, PassphraseNo},
		{platformtest.Response{ExitCode: 255, Stderr: `Load key "id": incorrect passphrase supplied to decrypt private key`}, PassphraseYes},
		{platformtest.Response{ExitCode: 255, Stderr: `Load key "id": bad permissions`}, PassphraseUnknown},
		{platformtest.Response{ExitCode: 255, Stderr: `Load key "id": invalid format`}, PassphraseUnknown},
		{platformtest.Response{ExitCode: 255, Stderr: `Load key "id": error in libcrypto`}, PassphraseUnknown},
	} {
		r := &platformtest.FakeRunner{Responses: map[string]platformtest.Response{key: tt.resp}}
		assert.Equal(t, tt.want, passphrase(context.Background(), r, path), tt.resp.Stderr)
	}
}

func TestAuthorizedKeysOwnedBySomeoneElse(t *testing.T) {
	home := t.TempDir()
	sshDir := filepath.Join(home, ".ssh")
	require.NoError(t, os.Mkdir(sshDir, 0o700))
	write(t, filepath.Join(sshDir, "authorized_keys"), edPub+"\n")
	// The test's files are ours; claim another uid owns the account.
	_, warnings, err := Check(context.Background(), Deps{FS: platform.OSFS{}, Home: home, UID: os.Getuid() + 1})
	require.NoError(t, err)
	assert.Contains(t, strings.Join(warnings, "\n"), "authorized_keys is owned by uid")
}
