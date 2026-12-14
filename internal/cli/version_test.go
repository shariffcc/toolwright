package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/platform/platformtest"
	"github.com/shariffcc/toolwright/internal/testutil"
	"github.com/shariffcc/toolwright/internal/tools/release"
)

func versionSampleCheck() release.Check {
	return release.Check{
		Current: "1.2.0",
		Latest: release.Latest{
			Version: "1.3.0", URL: "https://github.com/shariffcc/toolwright/releases/tag/v1.3.0",
			PublishedAt: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
		},
		Status:  release.StatusUpdate,
		Install: release.Install{Method: release.MethodApt, Executable: "/usr/bin/tw", Upgrade: "sudo apt update && sudo apt install --only-upgrade toolwright"},
	}
}

func TestRenderVersionCheckGolden(t *testing.T) {
	r, buf := plainRenderer()
	renderVersionCheck(r, versionSampleCheck())
	testutil.Golden(t, "version_check_plain", buf.Bytes())
	netJSONGolden(t, "version_check_json", versionSampleCheck())
}

// versionFakeGitHub points --check at a local server and the executable
// at /usr/bin/tw for the test's duration.
func versionFakeGitHub(t *testing.T, h http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	oldURL, oldExe := versionReleasesURL, versionExecutable
	versionReleasesURL = srv.URL
	versionExecutable = func() (string, error) { return "/usr/bin/tw", nil }
	t.Cleanup(func() { versionReleasesURL, versionExecutable = oldURL, oldExe })
}

func TestVersionCheckJSON(t *testing.T) {
	isolate(t)
	versionFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/repos/shariffcc/toolwright/releases/latest", r.URL.Path)
		fmt.Fprint(w, `{"tag_name":"v9.9.9","html_url":"https://github.com/shariffcc/toolwright/releases/tag/v9.9.9"}`)
	})
	runner := &platformtest.FakeRunner{
		Installed: map[string]bool{"dpkg": true},
		Responses: map[string]platformtest.Response{"dpkg -S /usr/bin/tw": {Stdout: "toolwright: /usr/bin/tw\n"}},
	}
	code, out, _ := runFake(t, platform.OSFS{Root: t.TempDir()}, runner, "version", "--check", "--json")
	require.Equal(t, apperr.ExitOK, code, out)

	var env struct {
		OK   bool           `json:"ok"`
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	assert.True(t, env.OK)
	// The usual version fields stay at the top level of data.
	for _, k := range []string{"version", "commit", "date", "go_version", "platform"} {
		assert.Contains(t, env.Data, k)
	}
	check := env.Data["check"].(map[string]any)
	assert.Equal(t, "9.9.9", check["latest"].(map[string]any)["version"])
	assert.Equal(t, release.StatusDev, check["status"], "tests run a dev build")
	assert.Equal(t, release.MethodDeb, check["install"].(map[string]any)["method"])
}

func TestVersionCheckPlain(t *testing.T) {
	isolate(t)
	versionFakeGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"tag_name":"v9.9.9","html_url":"https://example.invalid/r"}`)
	})
	code, out, _ := runFake(t, platform.OSFS{Root: t.TempDir()}, &platformtest.FakeRunner{}, "version", "--check", "--plain")
	assert.Equal(t, apperr.ExitOK, code)
	assert.Contains(t, out, "tw dev")
	assert.Contains(t, out, "latest:")
	assert.Contains(t, out, "go install github.com/shariffcc/toolwright/cmd/tw@latest")
}

func TestVersionCheckWithoutNetwork(t *testing.T) {
	isolate(t)
	old := versionHTTPClient
	// A dialer that fails like a machine without any route.
	versionHTTPClient = &http.Client{Transport: &http.Transport{
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ENETUNREACH)}
		},
	}}
	t.Cleanup(func() { versionHTTPClient = old })

	code, out, _ := run(t, "version", "--check", "--json")
	assert.Equal(t, apperr.ExitError, code)
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	assert.Equal(t, string(apperr.CodeNetworkUnavailable), env.Error.Code)
	assert.Contains(t, env.Error.Message, "could not reach GitHub")
}

func TestVersionCheckOtherTransportErrorIsInternal(t *testing.T) {
	isolate(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close() // refused: the network works, GitHub (here) does not answer
	old := versionReleasesURL
	versionReleasesURL = srv.URL
	t.Cleanup(func() { versionReleasesURL = old })

	code, out, _ := run(t, "version", "--check", "--json")
	assert.Equal(t, apperr.ExitError, code)
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	assert.Equal(t, string(apperr.CodeInternal), env.Error.Code)
	assert.Contains(t, env.Error.Message, "connection refused", "the cause is in the message")
}

func TestVersionCheckGitHubError(t *testing.T) {
	isolate(t)
	versionFakeGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "rate limited", http.StatusForbidden)
	})
	code, _, stderr := run(t, "version", "--check")
	assert.Equal(t, apperr.ExitError, code)
	assert.Contains(t, stderr, "403")
}

// Without --check, `tw version` never touches the network: the server
// would fail the test if it were asked.
func TestVersionWithoutCheckStaysOffline(t *testing.T) {
	isolate(t)
	versionFakeGitHub(t, func(http.ResponseWriter, *http.Request) { t.Error("version without --check asked GitHub") })
	code, out, _ := run(t, "version", "--json")
	assert.Equal(t, apperr.ExitOK, code)
	assert.NotContains(t, out, `"check"`)
}
