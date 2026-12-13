package docker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/dockerx"
	"github.com/shariffcc/toolwright/internal/platform"
)

// fakeDaemon answers from fields; values follow the shapes of the Engine
// API docs' examples.
type fakeDaemon struct {
	list       []dockerx.Container
	listErr    error
	details    map[string]dockerx.ContainerDetails
	stats      map[string]dockerx.Stats
	df         dockerx.DiskUsage
	dfErr      error
	networks   []dockerx.Network
	statsAsked []string
}

func (f *fakeDaemon) Containers(context.Context, bool) ([]dockerx.Container, error) {
	return f.list, f.listErr
}

func (f *fakeDaemon) Inspect(_ context.Context, id string) (dockerx.ContainerDetails, error) {
	d, ok := f.details[id]
	if !ok {
		return d, fmt.Errorf("no such container: %s", id)
	}
	return d, nil
}

func (f *fakeDaemon) StatsAll(_ context.Context, ids []string) []dockerx.StatsResult {
	f.statsAsked = ids
	out := make([]dockerx.StatsResult, 0, len(ids))
	for _, id := range ids {
		st, ok := f.stats[id]
		var err error
		if !ok {
			err = errors.New("timed out")
		}
		out = append(out, dockerx.StatsResult{ID: id, Stats: st, Err: err})
	}
	return out
}

func (f *fakeDaemon) DiskUsage(context.Context) (dockerx.DiskUsage, error) { return f.df, f.dfErr }

func (f *fakeDaemon) Networks(context.Context) ([]dockerx.Network, error) { return f.networks, nil }

func sampleDaemon(logDir string) *fakeDaemon {
	return &fakeDaemon{
		list: []dockerx.Container{
			{ID: "aaa", Name: "web", Image: "nginx:1.27", State: "running", Status: "Up 2 hours (healthy)",
				Ports: []dockerx.ContainerPort{{IP: "0.0.0.0", PrivatePort: 80, PublicPort: 8080, Proto: "tcp"}}},
			{ID: "bbb", Name: "api", Image: "app:latest", State: "running", Status: "Up 5 minutes (unhealthy)"},
			{ID: "ccc", Name: "migrate", Image: "app:latest", State: "exited", Status: "Exited (0) 3 days ago"},
			{ID: "ddd", Name: "worker", Image: "app:latest", State: "restarting", Status: "Restarting (1) 10 seconds ago"},
			{ID: "eee", Name: "batch", Image: "app:latest", State: "exited", Status: "Exited (137) 1 hour ago"},
		},
		details: map[string]dockerx.ContainerDetails{
			"aaa": {ID: "aaa", Health: "healthy", LogPath: filepath.Join(logDir, "aaa-json.log")},
			"bbb": {ID: "bbb", Health: "unhealthy", FailingStreak: 4},
			"ccc": {ID: "ccc"},
			"ddd": {ID: "ddd", RestartCount: 12, ExitCode: 1},
			"eee": {ID: "eee", ExitCode: 137, OOMKilled: true},
		},
		stats: map[string]dockerx.Stats{
			"aaa": {CPUPercent: 1.5, CPUKnown: true, MemUsage: 20 << 20, MemLimit: 1 << 30, MemPercent: 1.95},
		},
		df: dockerx.DiskUsage{
			LayersSize: 5 << 30,
			Images: []dockerx.ImageUsage{
				{ID: "sha256:a", RepoTags: []string{"nginx:1.27"}, Size: 200 << 20, Containers: 1},
				{ID: "sha256:b", RepoTags: []string{"<none>:<none>"}, Size: 100 << 20, Containers: 0},
			},
			Containers: []dockerx.ContainerUsage{{ID: "aaa", SizeRw: 1000}, {ID: "ccc", State: "exited", SizeRw: 500}},
			Volumes: []dockerx.VolumeUsage{
				{Name: "pgdata", UsageData: &struct {
					Size     int64 `json:"Size"`
					RefCount int64 `json:"RefCount"`
				}{Size: 4000, RefCount: 1}},
				{Name: "old", UsageData: &struct {
					Size     int64 `json:"Size"`
					RefCount int64 `json:"RefCount"`
				}{Size: 600, RefCount: 0}},
			},
			BuildCache: []dockerx.BuildCacheUsage{{ID: "b1", Size: 300}, {ID: "b2", Size: 999, Shared: true}},
		},
		networks: []dockerx.Network{{Name: "bridge", Driver: "bridge", Scope: "local"}},
	}
}

func TestRun(t *testing.T) {
	logDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(logDir, "aaa-json.log"), make([]byte, 1234), 0o600))
	d := sampleDaemon(logDir)
	rep, warnings, err := Run(context.Background(), Deps{Daemon: d, FS: platform.OSFS{}})
	require.NoError(t, err)
	assert.True(t, rep.Available)
	assert.Equal(t, []string{"aaa", "bbb"}, d.statsAsked, "stats only for running containers")
	assert.Equal(t, []string{"CPU and memory unavailable for 1 running container(s)"}, warnings)

	names := make([]string, 0, len(rep.Containers))
	problems := map[string]string{}
	for _, c := range rep.Containers {
		names = append(names, c.Name)
		problems[c.Name] = c.Problem
	}
	assert.Equal(t, []string{"api", "batch", "worker", "web", "migrate"}, names, "problems, then running, then by name")
	assert.Equal(t, map[string]string{
		"api": ProblemUnhealthy, "batch": ProblemOOMKilled, "worker": ProblemRestarting, "web": "", "migrate": "",
	}, problems, "exit 0 is not a problem")
	assert.Equal(t, 2, rep.Running)
	assert.Equal(t, 3, rep.Problems)

	web := rep.Containers[3]
	require.NotNil(t, web.Stats)
	assert.InDelta(t, 1.5, web.Stats.CPUPercent, 0.01)
	require.NotNil(t, web.LogBytes)
	assert.EqualValues(t, 1234, *web.LogBytes)
	assert.Nil(t, rep.Containers[0].LogBytes, "no LogPath: another log driver")
	assert.Equal(t, 12, rep.Containers[2].Restarts)

	assert.Equal(t, Images{Count: 2, Dangling: 1, DanglingBytes: 100 << 20}, rep.Images)
	assert.Equal(t, Volumes{Count: 2, Unused: 1, UnusedBytes: 600}, rep.Volumes)
	assert.Equal(t, &Disk{ImagesBytes: 5 << 30, ContainersBytes: 1500, VolumesBytes: 4600, BuildCacheBytes: 300}, rep.Disk)
	assert.Len(t, rep.Networks, 1)
}

func TestLogsNeedRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read any file")
	}
	dir := filepath.Join(t.TempDir(), "containers")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "aaa-json.log"), nil, 0o600))
	require.NoError(t, os.Chmod(dir, 0o700&^0o100)) // like /var/lib/docker for a user: no search permission
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

	rep, warnings, err := Run(context.Background(), Deps{Daemon: sampleDaemon(dir), FS: platform.OSFS{}})
	require.NoError(t, err)
	assert.Contains(t, warnings, "container log sizes need root: run with sudo to see them")
	for _, c := range rep.Containers {
		assert.Nil(t, c.LogBytes)
		assert.Equal(t, c.Name == "web", c.LogNeedsRoot, c.Name) // only web has a log file
	}
}

func TestWithoutDockerIsAWarning(t *testing.T) {
	d := &fakeDaemon{listErr: fmt.Errorf("%w (/var/run/docker.sock)", dockerx.ErrUnavailable)}
	rep, warnings, err := Run(context.Background(), Deps{Daemon: d, FS: platform.OSFS{}})
	require.NoError(t, err)
	assert.False(t, rep.Available)
	assert.NotNil(t, rep.Containers)
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "docker skipped")
}

func TestNoSocketAccessIsAnError(t *testing.T) {
	d := &fakeDaemon{listErr: apperr.New(apperr.CodePermissionDenied, "no access to /var/run/docker.sock")}
	_, _, err := Run(context.Background(), Deps{Daemon: d, FS: platform.OSFS{}})
	assert.Equal(t, apperr.CodePermissionDenied, apperr.CodeOf(err))
}

func TestDiskUsageFailureIsAWarning(t *testing.T) {
	d := sampleDaemon(t.TempDir())
	d.dfErr = context.DeadlineExceeded
	rep, warnings, err := Run(context.Background(), Deps{Daemon: d, FS: platform.OSFS{}})
	require.NoError(t, err)
	assert.Nil(t, rep.Disk)
	assert.Contains(t, warnings, "disk usage unavailable: context deadline exceeded")
}

func TestInspectFailuresAreCounted(t *testing.T) {
	d := sampleDaemon(t.TempDir())
	delete(d.details, "bbb")
	rep, warnings, err := Run(context.Background(), Deps{Daemon: d, FS: platform.OSFS{}})
	require.NoError(t, err)
	assert.Contains(t, warnings, "details (health, restarts, logs) unavailable for 1 container(s)")
	assert.Equal(t, 2, rep.Problems, "api's health is unknown now")
}

// A log path that is a symlink is not followed: its size stays unknown.
func TestLogSymlinkIsNotFollowed(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "secret"), make([]byte, 999), 0o600))
	require.NoError(t, os.Symlink(filepath.Join(dir, "secret"), filepath.Join(dir, "aaa-json.log")))
	rep, _, err := Run(context.Background(), Deps{Daemon: sampleDaemon(dir), FS: platform.OSFS{}})
	require.NoError(t, err)
	for _, c := range rep.Containers {
		assert.Nil(t, c.LogBytes, c.Name)
		assert.False(t, c.LogNeedsRoot, c.Name)
	}
}
