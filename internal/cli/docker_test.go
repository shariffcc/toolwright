package cli

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/dockerx"
	"github.com/shariffcc/toolwright/internal/testutil"
	"github.com/shariffcc/toolwright/internal/tools/docker"
)

func TestRenderDockerGolden(t *testing.T) {
	r, buf := plainRenderer()
	log := int64(48 << 20)
	renderDocker(r, docker.Report{
		Available: true, Running: 2, Problems: 2,
		Containers: []docker.Container{
			{Name: "api", Image: "app:latest", State: "running", Health: "unhealthy", Problem: docker.ProblemUnhealthy,
				Stats: &dockerx.Stats{CPUPercent: 87.5, CPUKnown: true, MemUsage: 300 << 20}},
			{Name: "worker", Image: "app:latest", State: "restarting", Restarts: 12, ExitCode: 1, Problem: docker.ProblemRestarting,
				LogNeedsRoot: true},
			{Name: "web", Image: "nginx:1.27", State: "running", Health: "healthy", LogBytes: &log,
				Stats: &dockerx.Stats{CPUPercent: 1.5, CPUKnown: true, MemUsage: 20 << 20},
				Ports: []dockerx.ContainerPort{
					{IP: "0.0.0.0", PrivatePort: 80, PublicPort: 8080, Proto: "tcp"},
					{IP: "::", PrivatePort: 80, PublicPort: 8080, Proto: "tcp"},
					{IP: "127.0.0.1", PrivatePort: 9000, PublicPort: 9000, Proto: "tcp"},
				}},
			{Name: "migrate", Image: "app:latest", State: "exited"},
		},
		Images:   docker.Images{Count: 12, Dangling: 3, DanglingBytes: 450 << 20},
		Volumes:  docker.Volumes{Count: 5, Unused: 2, UnusedBytes: 1200 << 20},
		Networks: []dockerx.Network{{Name: "app_default"}, {Name: "bridge"}, {Name: "host"}, {Name: "none"}},
		Disk:     &docker.Disk{ImagesBytes: 5 << 30, ContainersBytes: 12 << 20, VolumesBytes: 2 << 30, BuildCacheBytes: 800 << 20},
	})
	testutil.Golden(t, "docker_plain", buf.Bytes())
}

// serveDocker starts a fake daemon on a unix socket and points DOCKER_HOST
// at it. Bodies follow the Engine API docs' examples.
func serveDocker(t *testing.T) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "docker.sock")
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "unix", sock)
	require.NoError(t, err)
	mux := http.NewServeMux()
	body := func(s string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(s)) }
	}
	mux.Handle("/containers/json", body(`[{"Id":"8dfafdbc3a40","Names":["/boring_feynman"],"Image":"ubuntu:latest",`+
		`"State":"exited","Status":"Exited (1) 2 minutes ago","Created":1367854155,"Ports":[]}]`))
	mux.Handle("/containers/8dfafdbc3a40/json", body(`{"Id":"8dfafdbc3a40","Name":"/boring_feynman","RestartCount":0,`+
		`"LogPath":"","State":{"ExitCode":1,"OOMKilled":false},"HostConfig":{"RestartPolicy":{"Name":"no"}}}`))
	mux.Handle("/system/df", body(`{"LayersSize":1092588,"Images":[],"Containers":[],"Volumes":[],"BuildCache":[]}`))
	mux.Handle("/networks", body(`[{"Name":"bridge","Driver":"bridge","Scope":"local"}]`))
	srv := &http.Server{Handler: mux} //nolint:gosec // test server
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	t.Setenv("DOCKER_HOST", "unix://"+sock)
}

func TestDockerJSON(t *testing.T) {
	isolate(t)
	serveDocker(t)
	code, out, stderr := run(t, "docker", "--json")
	require.Equal(t, apperr.ExitOK, code, "problems are shown, not an exit code: %s", stderr)
	var env struct {
		Tool string        `json:"tool"`
		Data docker.Report `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &env))
	assert.Equal(t, "docker", env.Tool)
	assert.True(t, env.Data.Available)
	require.Len(t, env.Data.Containers, 1)
	assert.Equal(t, docker.ProblemExited, env.Data.Containers[0].Problem)
	assert.Equal(t, 1, env.Data.Problems)
	assert.EqualValues(t, 1092588, env.Data.Disk.ImagesBytes)
}

func TestDockerWithoutSocketWarnsAndExits0(t *testing.T) {
	isolate(t)
	t.Setenv("DOCKER_HOST", "unix://"+filepath.Join(t.TempDir(), "missing.sock"))
	code, out, stderr := run(t, "docker")
	assert.Equal(t, apperr.ExitOK, code)
	assert.Empty(t, out)
	assert.Contains(t, stderr, "docker skipped")
}

func TestPublishedPorts(t *testing.T) {
	assert.Equal(t, "-", publishedPorts([]dockerx.ContainerPort{{PrivatePort: 80, Proto: "tcp"}}))
}
