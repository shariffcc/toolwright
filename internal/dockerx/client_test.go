package dockerx

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
)

// fakeDaemon serves handler on a unix socket in a temp dir, standing in for
// dockerd. It returns the socket path.
func fakeDaemon(t *testing.T, handler http.Handler) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "docker.sock")
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "unix", sock)
	require.NoError(t, err)
	srv := &http.Server{Handler: handler} //nolint:gosec // test server
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() }) // runs after the test finishes
	return sock
}

func TestVersion(t *testing.T) {
	sock := fakeDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/version", r.URL.Path)
		_, _ = w.Write([]byte(`{"Version":"29.1.3","ApiVersion":"1.52","Os":"linux","Arch":"amd64"}`))
	}))
	v, err := New(sock).Version(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "29.1.3", v.Version)
}

func TestHTTPErrorIncludesDaemonMessage(t *testing.T) {
	sock := fakeDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"message":"disk on fire"}`))
	}))
	_, err := New(sock).Version(context.Background())
	assert.ErrorContains(t, err, "disk on fire")
}

func TestMissingSocketIsUnavailable(t *testing.T) {
	_, err := New(filepath.Join(t.TempDir(), "nope.sock")).Version(context.Background())
	assert.True(t, errors.Is(err, ErrUnavailable), err)
}

func TestPermissionDenied(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can connect regardless of socket permissions")
	}
	sock := fakeDaemon(t, http.NotFoundHandler())
	require.NoError(t, os.Chmod(sock, 0o000))
	_, err := New(sock).Version(context.Background())
	assert.Equal(t, apperr.CodePermissionDenied, apperr.CodeOf(err))
}

func TestSocketFromEnv(t *testing.T) {
	env := func(v string) func(string) string { return func(string) string { return v } }
	assert.Equal(t, "/run/user/1000/docker.sock", SocketFromEnv(env("unix:///run/user/1000/docker.sock")))
	assert.Equal(t, DefaultSocket, SocketFromEnv(env("tcp://10.0.0.1:2375")))
	assert.Equal(t, DefaultSocket, SocketFromEnv(env("")))
}

func TestPublishedPorts(t *testing.T) {
	sock := fakeDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/containers/json", r.URL.Path)
		_, _ = w.Write([]byte(`[
		  {"Names":["/web"],"Ports":[{"IP":"0.0.0.0","PrivatePort":80,"PublicPort":8080,"Type":"tcp"},{"PrivatePort":443,"Type":"tcp"}]},
		  {"Names":["/dns"],"Ports":[{"IP":"::","PrivatePort":53,"PublicPort":5353,"Type":"udp"}]}
		]`))
	}))
	got, err := New(sock).PublishedPorts(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []PublishedPort{
		{Container: "web", Proto: "tcp", PublicPort: 8080, IP: "0.0.0.0"},
		{Container: "dns", Proto: "udp", PublicPort: 5353, IP: "::"},
	}, got)
}

func TestNetworks(t *testing.T) {
	// Shape from the Engine API docs' NetworkList example.
	sock := fakeDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/networks", r.URL.Path)
		_, _ = w.Write([]byte(`[
			{"Name":"bridge","Id":"f2de39df4171","Scope":"local","Driver":"bridge","Containers":{}},
			{"Name":"app_default","Id":"7a3e4e1fd0c2","Scope":"local","Driver":"bridge"},
			{"Name":"none","Id":"e086a3893b05","Scope":"local","Driver":"null"},
			{"Name":"host","Id":"13e871235c67","Scope":"local","Driver":"host"}]`))
	}))
	nets, err := New(sock).Networks(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []Network{
		{Name: "app_default", Driver: "bridge", Scope: "local"}, {Name: "bridge", Driver: "bridge", Scope: "local"},
		{Name: "host", Driver: "host", Scope: "local"}, {Name: "none", Driver: "null", Scope: "local"},
	}, nets)
}
