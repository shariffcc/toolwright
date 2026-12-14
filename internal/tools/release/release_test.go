package release

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/platform"
	"github.com/shariffcc/toolwright/internal/platform/platformtest"
)

func TestFetch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/repos/shariffcc/toolwright/releases/latest", r.URL.Path)
		assert.Equal(t, "toolwright/1.2.0", r.Header.Get("User-Agent"))
		assert.Equal(t, "application/vnd.github+json", r.Header.Get("Accept"))
		fmt.Fprint(w, `{"tag_name":"v1.3.0","html_url":"https://github.com/shariffcc/toolwright/releases/tag/v1.3.0","published_at":"2026-12-01T10:00:00Z","body":"ignored"}`)
	}))
	defer srv.Close()

	got, err := Fetch(context.Background(), Deps{BaseURL: srv.URL + "/"}, "toolwright/1.2.0")
	require.NoError(t, err)
	assert.Equal(t, "1.3.0", got.Version)
	assert.Equal(t, "https://github.com/shariffcc/toolwright/releases/tag/v1.3.0", got.URL)
	assert.Equal(t, 2026, got.PublishedAt.Year())
}

func TestFetchErrors(t *testing.T) {
	limited := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message":"API rate limit exceeded"}`, http.StatusForbidden)
	}))
	defer limited.Close()
	_, err := Fetch(context.Background(), Deps{BaseURL: limited.URL}, "toolwright/dev")
	require.ErrorIs(t, err, ErrHTTP)
	assert.Contains(t, err.Error(), "403")

	gone := httptest.NewServer(http.NotFoundHandler())
	url := gone.URL
	gone.Close()
	_, err = Fetch(context.Background(), Deps{BaseURL: url}, "toolwright/dev")
	require.Error(t, err)
	assert.False(t, errors.Is(err, ErrHTTP), "a transport error is not an HTTP answer")
}

func TestCompare(t *testing.T) {
	v := func(s string) Version {
		got, ok := ParseVersion(s)
		require.True(t, ok, s)
		return got
	}
	tests := []struct {
		a, b string
		want int
	}{
		{"1.2.3", "v1.2.3", 0},
		{"1.2.3", "1.3.0", -1},
		{"1.10.0", "1.9.9", 1},
		{"2.0.0", "1.99.99", 1},
		{"1.2.0-rc.1", "1.2.0", -1},
		{"1.2.0-rc.2", "1.2.0-rc.10", -1},
		{"1.2.0-alpha", "1.2.0-alpha.1", -1},
		{"1.2.0-1", "1.2.0-alpha", -1},
		{"1.2.0+build.5", "1.2.0", 0},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, Compare(v(tt.a), v(tt.b)), "%s vs %s", tt.a, tt.b)
	}
	for _, bad := range []string{"dev", "", "1.2", "1.x.3", "(devel)"} {
		_, ok := ParseVersion(bad)
		assert.False(t, ok, bad)
	}
}

func TestNewCheck(t *testing.T) {
	latest := Latest{Version: "1.3.0"}
	assert.Equal(t, StatusUpdate, NewCheck("1.2.0", latest, Install{}).Status)
	assert.Equal(t, StatusUpToDate, NewCheck("v1.3.0", latest, Install{}).Status)
	assert.Equal(t, StatusNewer, NewCheck("1.4.0-rc.1", latest, Install{}).Status)
	c := NewCheck("dev", latest, Install{})
	assert.Equal(t, StatusDev, c.Status)
	assert.Equal(t, "dev", c.Current)
}

func TestDetectInstall(t *testing.T) {
	ctx := context.Background()
	owned := &platformtest.FakeRunner{
		Installed: map[string]bool{"dpkg": true},
		Responses: map[string]platformtest.Response{"dpkg -S /usr/bin/tw": {Stdout: "toolwright: /usr/bin/tw\n"}},
	}
	emptyRoot := platform.OSFS{Root: t.TempDir()}

	in := DetectInstall(ctx, InstallDeps{FS: emptyRoot, Runner: owned}, "/usr/bin/tw")
	assert.Equal(t, MethodDeb, in.Method)
	assert.Contains(t, in.Upgrade, "install.sh")
	cmds := owned.Cmds()
	require.Len(t, cmds, 1)
	assert.True(t, cmds[0].Detach)

	aptRoot := t.TempDir()
	writeFile(t, aptRoot, "/etc/apt/sources.list.d/toolwright.list", "deb [signed-by=/usr/share/keyrings/toolwright.gpg] https://shariffcc.github.io/toolwright stable main\n")
	in = DetectInstall(ctx, InstallDeps{FS: platform.OSFS{Root: aptRoot}, Runner: owned}, "/usr/bin/tw")
	assert.Equal(t, MethodApt, in.Method)
	assert.Contains(t, in.Upgrade, "apt install --only-upgrade toolwright")

	// dpkg says another package (or none, exit 1) owns the path.
	other := &platformtest.FakeRunner{
		Installed: map[string]bool{"dpkg": true},
		Responses: map[string]platformtest.Response{
			"dpkg -S /usr/bin/tw":               {Stdout: "tw-other: /usr/bin/tw\n"},
			"dpkg -S /usr/local/bin/toolwright": {ExitCode: 1, Stderr: "dpkg-query: no path found matching pattern"},
			"dpkg -S /home/me/go/bin/tw":        {ExitCode: 1},
		},
	}
	assert.Equal(t, MethodGo, DetectInstall(ctx, InstallDeps{FS: emptyRoot, Runner: other}, "/usr/bin/tw").Method)
	assert.Equal(t, MethodScript, DetectInstall(ctx, InstallDeps{FS: emptyRoot, Runner: other}, "/usr/local/bin/toolwright").Method)
	in = DetectInstall(ctx, InstallDeps{FS: emptyRoot, Runner: other}, "/home/me/go/bin/tw")
	assert.Equal(t, MethodGo, in.Method)
	assert.Equal(t, "go install github.com/shariffcc/toolwright/cmd/tw@latest", in.Upgrade)

	// Without dpkg to run, its file list decides.
	listRoot := t.TempDir()
	writeFile(t, listRoot, "/var/lib/dpkg/info/toolwright:arm64.list", "/.\n/usr\n/usr/bin\n/usr/bin/tw\n")
	noDpkg := &platformtest.FakeRunner{}
	assert.Equal(t, MethodDeb, DetectInstall(ctx, InstallDeps{FS: platform.OSFS{Root: listRoot}, Runner: noDpkg}, "/usr/bin/tw").Method)
	assert.Equal(t, MethodGo, DetectInstall(ctx, InstallDeps{FS: platform.OSFS{Root: listRoot}, Runner: noDpkg}, "/usr/local/bin/tw").Method)
}

func writeFile(t *testing.T, root, name, body string) {
	t.Helper()
	p := filepath.Join(root, name)
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
}
