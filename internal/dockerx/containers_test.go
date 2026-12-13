package dockerx

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/testutil"
)

func TestContainersAll(t *testing.T) {
	sock := fakeDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/containers/json", r.URL.Path)
		assert.Equal(t, "1", r.URL.Query().Get("all"))
		_, _ = w.Write([]byte(`[
		  {"Id":"aaa","Names":["/web"],"Image":"nginx:1.27","State":"running","Status":"Up 2 hours (healthy)","Created":1797152262,
		   "Ports":[{"IP":"0.0.0.0","PrivatePort":80,"PublicPort":8080,"Type":"tcp"},{"PrivatePort":443,"Type":"tcp"}]},
		  {"Id":"bbb","Names":["/job"],"Image":"alpine","State":"exited","Status":"Exited (1) 3 days ago","Created":1797000000,"Ports":[]}
		]`))
	}))
	got, err := New(sock).Containers(context.Background(), true)
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, Container{
		ID: "aaa", Name: "web", Image: "nginx:1.27", State: "running", Status: "Up 2 hours (healthy)",
		Created: time.Unix(1797152262, 0).UTC(),
		Ports: []ContainerPort{
			{IP: "0.0.0.0", PrivatePort: 80, PublicPort: 8080, Proto: "tcp"},
			{PrivatePort: 443, Proto: "tcp"},
		},
	}, got[0])
	assert.Equal(t, "exited", got[1].State)
	assert.NotNil(t, got[1].Ports, "empty list, not null, in JSON")
}

func TestInspect(t *testing.T) {
	sock := fakeDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/containers/web/json":
			_, _ = w.Write([]byte(`{"Id":"aaa","Name":"/web","RestartCount":4,"LogPath":"/var/lib/docker/containers/aaa/aaa-json.log",
			  "State":{"ExitCode":0,"OOMKilled":false,"StartedAt":"2026-12-13T08:00:00.123456789Z","FinishedAt":"0001-01-01T00:00:00Z",
			           "Health":{"Status":"unhealthy","FailingStreak":3}},
			  "HostConfig":{"RestartPolicy":{"Name":"unless-stopped"}}}`))
		case "/containers/job/json":
			_, _ = w.Write([]byte(`{"Id":"bbb","Name":"/job","State":{"ExitCode":137,"OOMKilled":true,"StartedAt":"","FinishedAt":"2026-12-10T00:00:00Z"},
			  "HostConfig":{"RestartPolicy":{"Name":"no"}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	c := New(sock)

	web, err := c.Inspect(context.Background(), "web")
	require.NoError(t, err)
	assert.Equal(t, ContainerDetails{
		ID: "aaa", Name: "web", RestartCount: 4, RestartPolicy: "unless-stopped",
		Health: "unhealthy", FailingStreak: 3,
		StartedAt: time.Date(2026, 12, 13, 8, 0, 0, 123456789, time.UTC),
		LogPath:   "/var/lib/docker/containers/aaa/aaa-json.log",
	}, web)

	job, err := c.Inspect(context.Background(), "job")
	require.NoError(t, err)
	assert.Empty(t, job.Health, "no healthcheck")
	assert.Equal(t, 137, job.ExitCode)
	assert.True(t, job.OOMKilled)
	assert.True(t, job.StartedAt.IsZero())

	_, err = c.Inspect(context.Background(), "gone")
	assert.Error(t, err)
}

func TestStatsAsksForTwoSamples(t *testing.T) {
	body := testutil.Fixture(t, "docker/stats-stream-false.json")
	sock := fakeDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/containers/aaa/stats", r.URL.Path)
		assert.Equal(t, "false", r.URL.Query().Get("stream"))
		assert.Empty(t, r.URL.Query().Get("one-shot"), "one-shot leaves precpu_stats empty")
		_, _ = w.Write(body)
	}))
	s, err := New(sock).Stats(context.Background(), "aaa")
	require.NoError(t, err)
	assert.True(t, s.CPUKnown)
}

func TestParseStatsFixtures(t *testing.T) {
	// A busy loop on one CPU, sampled with stream=false: about 100%.
	s, err := ParseStats(testutil.Fixture(t, "docker/stats-stream-false.json"))
	require.NoError(t, err)
	assert.True(t, s.CPUKnown)
	assert.InDelta(t, 100, s.CPUPercent, 5)
	assert.Positive(t, s.MemUsage)
	assert.Positive(t, s.MemLimit)
	assert.Greater(t, s.MemPercent, 0.0)

	// one-shot=true: no previous sample, so CPU% is unknown, not 0 or huge.
	s, err = ParseStats(testutil.Fixture(t, "docker/stats-one-shot.json"))
	require.NoError(t, err)
	assert.False(t, s.CPUKnown)
	assert.Zero(t, s.CPUPercent)
	assert.Positive(t, s.MemUsage)
}

func TestComputeStatsCgroupV1Memory(t *testing.T) {
	var r rawStats
	r.Memory.Usage, r.Memory.Limit = 1000, 4000
	// v1 has both keys; the hierarchical total is the one docker stats uses.
	r.Memory.Stats = map[string]int64{"total_inactive_file": 200, "inactive_file": 50}
	r.CPU.Usage.Total, r.CPU.System = 300, 2000
	r.CPU.Usage.PerCPU = []uint64{1, 2} // v1: CPU count from per-CPU usage
	r.PreCPU.Usage.Total, r.PreCPU.System = 100, 1000
	s := computeStats(r)
	assert.Equal(t, int64(800), s.MemUsage)
	assert.InDelta(t, 20.0, s.MemPercent, 0.001)
	assert.InDelta(t, 40.0, s.CPUPercent, 0.001) // 200/1000 * 2 CPUs * 100
}

func TestValidateRef(t *testing.T) {
	for _, ok := range []string{"web", "my_app.1", "3f4e5d6c7b8a", "A-b"} {
		assert.NoError(t, ValidateRef(ok), ok)
	}
	for _, bad := range []string{"", ".", "..", "../images", "a/b", "-rm", "_x", "web?x=1", "a b", "a%2f"} {
		assert.ErrorIs(t, ValidateRef(bad), ErrInvalidRef, bad)
	}
}

func TestInspectAndStatsRejectBadRefs(t *testing.T) {
	sock := fakeDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("daemon must not be called, got %s", r.URL.Path)
	}))
	c := New(sock)
	_, err := c.Inspect(context.Background(), "../../images/json")
	assert.ErrorIs(t, err, ErrInvalidRef)
	_, err = c.Stats(context.Background(), "..")
	assert.ErrorIs(t, err, ErrInvalidRef)
}

// StatsAll runs at most limit samples at once and stops at the deadline;
// finished samples are kept.
func TestStatsAllBoundedWithDeadline(t *testing.T) {
	body := testutil.Fixture(t, "docker/stats-stream-false.json")
	var mu sync.Mutex
	running, peak := 0, 0
	sock := fakeDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		running++
		peak = max(peak, running)
		mu.Unlock()
		defer func() { mu.Lock(); running--; mu.Unlock() }()
		if strings.Contains(r.URL.Path, "slow") {
			<-r.Context().Done() // never answers in time
			return
		}
		time.Sleep(20 * time.Millisecond)
		_, _ = w.Write(body)
	}))
	ids := []string{"a", "b", "c", "d", "e", "slow1", "f", "bad/ref"}
	got := New(sock).statsAll(context.Background(), ids, 2, 500*time.Millisecond)

	require.Len(t, got, len(ids))
	for i, r := range got {
		assert.Equal(t, ids[i], r.ID, "results keep the order of ids")
		switch r.ID {
		case "slow1":
			assert.Error(t, r.Err)
		case "bad/ref":
			assert.ErrorIs(t, r.Err, ErrInvalidRef)
		default:
			require.NoError(t, r.Err, r.ID)
			assert.True(t, r.Stats.CPUKnown)
		}
	}
	assert.LessOrEqual(t, peak, 2)
}
