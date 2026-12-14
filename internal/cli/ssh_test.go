package cli

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/output"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/platform/platformtest"
	"github.com/shariffcc/toolwright/internal/testutil"
	"github.com/shariffcc/toolwright/internal/tools/ssh"
)

func sshSampleReport() ssh.Report {
	return ssh.Report{
		Dir: "/home/you/.ssh", Exists: true, DirMode: "0700",
		Keys: []ssh.Key{
			{File: "/home/you/.ssh/id_ed25519", Kind: ssh.KindPrivate, PublicFile: "/home/you/.ssh/id_ed25519.pub", Type: "ED25519", Bits: 256,
				Fingerprint: "SHA256:P13GnfitFVbYr2UrDuL71MnY2yWN+8pay1tCN9rqSpE", Comment: "you@laptop", Mode: "0600", Passphrase: ssh.PassphraseYes},
			{File: "/home/you/.ssh/deploy", Kind: ssh.KindPrivate, Type: "ED25519", Bits: 256,
				Fingerprint: "SHA256:qsJfL4DUpZRMjdvmKbH307+Vg6QIKpNivRYw0urPq/0", Mode: "0644", Passphrase: ssh.PassphraseUnknown,
				Problem: "group/others have access (chmod 600 /home/you/.ssh/deploy)"},
			{File: "/home/you/.ssh/github.pub", Kind: ssh.KindPublic, Type: "RSA", Bits: 4096,
				Fingerprint: "SHA256:lKYVZ8kNpl0ZF4QJZ7HNFr3VOtDqT3K6QhtbkjItYjs", Comment: "old", Mode: "0644"},
		},
		AuthorizedKeys: []ssh.AuthorizedKey{
			{Line: 1, Type: "ED25519", Bits: 256, Fingerprint: "SHA256:P13GnfitFVbYr2UrDuL71MnY2yWN+8pay1tCN9rqSpE", Comment: "you@laptop"},
			{Line: 2, Type: "ED25519", Bits: 256, Fingerprint: "SHA256:qsJfL4DUpZRMjdvmKbH307+Vg6QIKpNivRYw0urPq/0", Comment: "backup",
				Options: []string{`from="10.0.0.0/8"`, `command="/usr/local/bin/backup"`, "no-pty"}},
			{Line: 4, Type: "ED25519", Bits: 256, Fingerprint: "SHA256:P13GnfitFVbYr2UrDuL71MnY2yWN+8pay1tCN9rqSpE", Comment: "you@laptop", DuplicateOf: 1},
		},
		Duplicates: 1,
		Hosts: []ssh.Host{
			{Patterns: []string{"web", "web.example.com"}, HostName: "203.0.113.10", User: "deploy", Port: "2222",
				IdentityFiles: []string{"~/.ssh/id_ed25519"}, File: "/home/you/.ssh/config", Line: 1},
			{Patterns: []string{"db"}, HostName: "10.0.0.7", ProxyJump: "web", File: "/home/you/.ssh/config", Line: 7},
		},
		FailedLogins: ssh.Logins{
			Status: ssh.LoginsOK, Source: "journal", Since: time.Date(2026, 12, 12, 14, 0, 0, 0, time.UTC), Total: 5,
			ByAddress: []ssh.Count{{Name: "198.51.100.7", Count: 4}, {Name: "127.0.0.1", Count: 1}},
			ByUser:    []ssh.Count{{Name: "root", Count: 3}, {Name: "admin", Count: 1}, {Name: "tester", Count: 1}},
		},
		Unsafe: 1,
	}
}

func TestRenderSSHGolden(t *testing.T) {
	r, buf := plainRenderer()
	renderSSH(r, sshSampleReport(), "/home/you")
	testutil.Golden(t, "ssh_plain", buf.Bytes())

	var js bytes.Buffer
	rep := sshSampleReport()
	require.NoError(t, output.WriteJSON(&js, output.NewEnvelope("ssh", "dev", rep, nil, sshCheckErr(rep))))
	testutil.Golden(t, "ssh_json", js.Bytes())
}

func TestRenderSSHBlockedLogins(t *testing.T) {
	r, buf := plainRenderer()
	renderSSH(r, ssh.Report{Dir: "/home/you/.ssh", FailedLogins: ssh.Logins{Status: ssh.LoginsBlocked, Hint: "needs the adm group"}}, "/home/you")
	assert.Contains(t, buf.String(), "~/.ssh does not exist")
	assert.Contains(t, buf.String(), "Failed logins (24h): blocked: needs the adm group")
}

// sshReadable makes sshd's log readable (or not) for one test.
func sshReadable(t *testing.T, ok bool) {
	t.Helper()
	old := sshJournalReadable
	sshJournalReadable = func() bool { return ok }
	t.Cleanup(func() { sshJournalReadable = old })
}

func sshWire(b []byte) []byte {
	return append(binary.BigEndian.AppendUint32(nil, uint32(len(b))), b...) //nolint:gosec // small test data
}

// sshTestKey writes a private key file (only its header matters) and its
// .pub, and returns the public key's base64 body: key material that must
// never show up in tw's output.
func sshTestKey(t *testing.T, dir, name string, mode os.FileMode) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	body := base64.StdEncoding.EncodeToString(append(sshWire([]byte("ssh-ed25519")), sshWire(pub)...))
	private := "-----BEGIN OPENSSH " + "PRIVATE KEY-----\nNOT-A-REAL-PRIVATE-BODY\n-----END OPENSSH PRIVATE KEY-----\n"
	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, []byte(private), mode))
	require.NoError(t, os.Chmod(path, mode)) // umask may have cut the mode
	require.NoError(t, os.WriteFile(path+".pub", []byte("ssh-ed25519 "+body+" me@test\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "authorized_keys"), []byte("ssh-ed25519 "+body+" me@test\n"), 0o600))
	return body
}

// sshHome builds /home/u/.ssh inside a fake root under t.TempDir() (which
// honors chmod, unlike the repo's filesystem) and points HOME at it. tw
// reads it through a.fs, so the paths it shows are /home/u/....
func sshHome(t *testing.T) (platform.OSFS, string) {
	t.Helper()
	fsys := testutil.BootedFS(t)
	sshDir := filepath.Join(fsys.Root, "home", "u", ".ssh")
	require.NoError(t, os.MkdirAll(sshDir, 0o700))
	require.NoError(t, os.Chmod(sshDir, 0o700))
	t.Setenv("HOME", "/home/u")
	return fsys, sshDir
}

const sshJournalCmd = "journalctl --no-pager --quiet --output=json --identifier=sshd --identifier=sshd-session --since=-86400s"

func sshRunner(t *testing.T) *platformtest.FakeRunner {
	return &platformtest.FakeRunner{
		Installed: map[string]bool{"ssh-keygen": true, "journalctl": true},
		Responses: map[string]platformtest.Response{
			"ssh-keygen -y -P  -f /home/u/.ssh/id_ed25519": {ExitCode: 255, Stderr: `Load key "id_ed25519": incorrect passphrase supplied to decrypt private key`},
			sshJournalCmd: {Stdout: string(testutil.Fixture(t, "ssh/debian-12/sshd-journal-json.json"))},
		},
	}
}

type sshEnvelope struct {
	OK    bool       `json:"ok"`
	Data  ssh.Report `json:"data"`
	Error *struct {
		Code apperr.Code `json:"code"`
	} `json:"error"`
}

func TestSSHCommandJSON(t *testing.T) {
	isolate(t)
	sshReadable(t, true)
	fsys, sshDir := sshHome(t)
	body := sshTestKey(t, sshDir, "id_ed25519", 0o600)
	runner := sshRunner(t)

	code, out, _ := runFake(t, fsys, runner, "ssh", "--json")
	require.Equal(t, apperr.ExitOK, code, out)
	var env sshEnvelope
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	assert.True(t, env.OK)
	assert.Equal(t, "/home/u/.ssh", env.Data.Dir)
	require.Len(t, env.Data.Keys, 1)
	assert.Equal(t, ssh.PassphraseYes, env.Data.Keys[0].Passphrase)
	assert.Len(t, env.Data.AuthorizedKeys, 1)
	assert.Equal(t, ssh.LoginsOK, env.Data.FailedLogins.Status)
	assert.Equal(t, "journal", env.Data.FailedLogins.Source)
	assert.Contains(t, runner.Calls(), sshJournalCmd)
	assert.NotContains(t, out, body, "key material never appears")
	assert.NotContains(t, out, "NOT-A-REAL-PRIVATE-BODY")
}

func TestSSHUnsafeKeyExits3(t *testing.T) {
	isolate(t)
	sshReadable(t, false)
	fsys, sshDir := sshHome(t)
	body := sshTestKey(t, sshDir, "id_ed25519", 0o644)

	code, out, stderr := runFake(t, fsys, sshRunner(t), "ssh", "--plain")
	assert.Equal(t, apperr.ExitCheckFailed, code)
	assert.Contains(t, out, "group/others have access")
	assert.Contains(t, out, "Failed logins (24h): blocked")
	assert.Contains(t, stderr, "unsafe permission")
	assert.NotContains(t, out+stderr, body)
}

func TestSSHWithoutSSHDir(t *testing.T) {
	isolate(t)
	sshReadable(t, true)
	t.Setenv("HOME", "/home/nobody")
	// No systemd and no auth.log in the fake root: logins are a warning.
	code, out, stderr := runFake(t, platform.OSFS{Root: t.TempDir()}, &platformtest.FakeRunner{}, "ssh", "--plain")
	assert.Equal(t, apperr.ExitOK, code)
	assert.Contains(t, out, "~/.ssh does not exist")
	assert.Contains(t, stderr, "failed logins skipped")
}
