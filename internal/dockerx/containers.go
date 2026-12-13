package dockerx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"
)

// ErrInvalidRef means a container ID or name has characters docker never
// uses in one.
var ErrInvalidRef = errors.New("invalid container ID or name")

// refPattern is what docker accepts as a container name (IDs are hex, so
// they match too).
var refPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

// ValidateRef checks a container ID or name before it goes into a URL path,
// so a value from outside (an MCP argument) cannot reach another endpoint.
func ValidateRef(ref string) error {
	if ref == "." || ref == ".." || !refPattern.MatchString(ref) {
		return fmt.Errorf("%w: %q", ErrInvalidRef, ref)
	}
	return nil
}

// Container is one entry of GET /containers/json?all=1.
type Container struct {
	ID      string          `json:"id"`
	Name    string          `json:"name"`
	Image   string          `json:"image"`
	State   string          `json:"state"`  // created | running | paused | restarting | removing | exited | dead
	Status  string          `json:"status"` // human text from the daemon, e.g. "Up 2 hours (healthy)"
	Created time.Time       `json:"created"`
	Ports   []ContainerPort `json:"ports"`
}

// ContainerPort is a port a container exposes, published on the host or not.
type ContainerPort struct {
	IP          string `json:"ip,omitempty"`
	PrivatePort int    `json:"private_port"`
	PublicPort  int    `json:"public_port,omitempty"` // 0: not published
	Proto       string `json:"proto"`
}

// Containers lists containers; all includes stopped ones.
func (c *Client) Containers(ctx context.Context, all bool) ([]Container, error) {
	var raw []struct {
		ID      string   `json:"Id"`
		Names   []string `json:"Names"`
		Image   string   `json:"Image"`
		State   string   `json:"State"`
		Status  string   `json:"Status"`
		Created int64    `json:"Created"`
		Ports   []struct {
			IP          string `json:"IP"`
			PrivatePort int    `json:"PrivatePort"`
			PublicPort  int    `json:"PublicPort"`
			Type        string `json:"Type"`
		} `json:"Ports"`
	}
	q := url.Values{}
	if all {
		q.Set("all", "1")
	}
	if err := c.get(ctx, "/containers/json", q, &raw); err != nil {
		return nil, err
	}
	out := make([]Container, 0, len(raw))
	for _, r := range raw {
		ct := Container{
			ID: r.ID, Image: r.Image, State: r.State, Status: r.Status,
			Created: time.Unix(r.Created, 0).UTC(), Ports: []ContainerPort{},
		}
		if len(r.Names) > 0 {
			ct.Name = strings.TrimPrefix(r.Names[0], "/")
		}
		for _, p := range r.Ports {
			ct.Ports = append(ct.Ports, ContainerPort{IP: p.IP, PrivatePort: p.PrivatePort, PublicPort: p.PublicPort, Proto: p.Type})
		}
		out = append(out, ct)
	}
	return out, nil
}

// ContainerDetails is the part of GET /containers/{id}/json that the list
// endpoint does not return.
type ContainerDetails struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	RestartCount  int       `json:"restart_count"`
	RestartPolicy string    `json:"restart_policy"` // no | always | unless-stopped | on-failure
	Health        string    `json:"health"`         // healthy | unhealthy | starting | "" (no healthcheck)
	FailingStreak int       `json:"failing_streak"`
	ExitCode      int       `json:"exit_code"`
	OOMKilled     bool      `json:"oom_killed"`
	StartedAt     time.Time `json:"started_at"`
	FinishedAt    time.Time `json:"finished_at"`
	LogPath       string    `json:"log_path"` // json-file log on the host; "" for other log drivers
}

// Inspect returns the details of one container.
func (c *Client) Inspect(ctx context.Context, id string) (ContainerDetails, error) {
	var raw struct {
		ID           string `json:"Id"`
		Name         string `json:"Name"`
		RestartCount int    `json:"RestartCount"`
		LogPath      string `json:"LogPath"`
		State        struct {
			ExitCode   int    `json:"ExitCode"`
			OOMKilled  bool   `json:"OOMKilled"`
			StartedAt  string `json:"StartedAt"`
			FinishedAt string `json:"FinishedAt"`
			Health     *struct {
				Status        string `json:"Status"`
				FailingStreak int    `json:"FailingStreak"`
			} `json:"Health"` // pointer: absent when the image has no healthcheck
		} `json:"State"`
		HostConfig struct {
			RestartPolicy struct {
				Name string `json:"Name"`
			} `json:"RestartPolicy"`
		} `json:"HostConfig"`
	}
	if err := ValidateRef(id); err != nil {
		return ContainerDetails{}, err
	}
	// PathEscape on top of ValidateRef: belt and braces for a URL path.
	if err := c.get(ctx, "/containers/"+url.PathEscape(id)+"/json", nil, &raw); err != nil {
		return ContainerDetails{}, err
	}
	d := ContainerDetails{
		ID: raw.ID, Name: strings.TrimPrefix(raw.Name, "/"), RestartCount: raw.RestartCount,
		RestartPolicy: raw.HostConfig.RestartPolicy.Name, ExitCode: raw.State.ExitCode,
		OOMKilled: raw.State.OOMKilled, LogPath: raw.LogPath,
		StartedAt: dockerTime(raw.State.StartedAt), FinishedAt: dockerTime(raw.State.FinishedAt),
	}
	if h := raw.State.Health; h != nil {
		d.Health, d.FailingStreak = h.Status, h.FailingStreak
	}
	return d, nil
}

// dockerTime parses the daemon's RFC 3339 times. "0001-01-01T00:00:00Z"
// (never) stays the zero time.
func dockerTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil || t.Year() <= 1 {
		return time.Time{}
	}
	return t
}

// Stats is one resource sample of a running container.
type Stats struct {
	// CPUPercent is relative to one CPU: 200 means two CPUs fully busy
	// (the same convention as `docker stats`). Valid only if CPUKnown.
	CPUPercent float64 `json:"cpu_percent"`
	CPUKnown   bool    `json:"cpu_known"`
	MemUsage   int64   `json:"mem_usage"` // bytes, page cache excluded
	MemLimit   int64   `json:"mem_limit"`
	MemPercent float64 `json:"mem_percent"`
}

// rawStats is the subset of GET /containers/{id}/stats used here.
type rawStats struct {
	CPU    rawCPU `json:"cpu_stats"`
	PreCPU rawCPU `json:"precpu_stats"`
	Memory struct {
		Usage int64            `json:"usage"`
		Limit int64            `json:"limit"`
		Stats map[string]int64 `json:"stats"`
	} `json:"memory_stats"`
}

type rawCPU struct {
	Usage struct {
		Total  uint64   `json:"total_usage"`
		PerCPU []uint64 `json:"percpu_usage"` // cgroup v1 only
	} `json:"cpu_usage"`
	System     uint64 `json:"system_cpu_usage"`
	OnlineCPUs int    `json:"online_cpus"`
}

// Stats takes one sample with stream=false. That call takes about a second,
// because the daemon reads the counters twice to fill precpu_stats.
// one-shot=true would answer at once but leaves precpu_stats empty, so CPU%
// could not be computed (checked against dockerd 29.1, see
// testdata/fixtures/docker). For several containers use StatsAll.
func (c *Client) Stats(ctx context.Context, id string) (Stats, error) {
	if err := ValidateRef(id); err != nil {
		return Stats{}, err
	}
	var raw rawStats
	q := url.Values{"stream": {"false"}}
	if err := c.get(ctx, "/containers/"+url.PathEscape(id)+"/stats", q, &raw); err != nil {
		return Stats{}, err
	}
	return computeStats(raw), nil
}

// StatsConcurrency and StatsTimeout bound StatsAll: each sample takes about
// a second, so 8 at a time with a 10 s budget covers ~80 running
// containers; the rest come back with an error instead of a hang.
const (
	StatsConcurrency = 8
	StatsTimeout     = 10 * time.Second
)

// StatsResult is one container's sample, or why there is none.
type StatsResult struct {
	ID    string
	Stats Stats
	Err   error
}

// StatsAll samples every container in ids, at most StatsConcurrency at a
// time and within StatsTimeout overall. Results are in the order of ids;
// a container that failed or ran out of time has Err set, the others are
// still returned.
func (c *Client) StatsAll(ctx context.Context, ids []string) []StatsResult {
	return c.statsAll(ctx, ids, StatsConcurrency, StatsTimeout)
}

func (c *Client) statsAll(ctx context.Context, ids []string, limit int, timeout time.Duration) []StatsResult {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	results := make([]StatsResult, len(ids))
	// errgroup.Group with SetLimit runs at most limit functions at once;
	// Go blocks while that many are running. Each goroutine writes only
	// its own index of results, so no lock is needed.
	var g errgroup.Group
	g.SetLimit(limit)
	for i, id := range ids {
		g.Go(func() error {
			st, err := c.Stats(ctx, id)
			results[i] = StatsResult{ID: id, Stats: st, Err: err}
			return nil // one container's error must not cancel the others
		})
	}
	_ = g.Wait()
	return results
}

// ParseStats computes Stats from a raw stats response body.
func ParseStats(body []byte) (Stats, error) {
	var raw rawStats
	if err := json.Unmarshal(body, &raw); err != nil {
		return Stats{}, fmt.Errorf("parsing docker stats: %w", err)
	}
	return computeStats(raw), nil
}

// computeStats uses the same formulas as the docker CLI.
func computeStats(r rawStats) Stats {
	var s Stats
	cpuDelta := float64(r.CPU.Usage.Total) - float64(r.PreCPU.Usage.Total)
	sysDelta := float64(r.CPU.System) - float64(r.PreCPU.System)
	cpus := r.CPU.OnlineCPUs
	if cpus == 0 {
		cpus = len(r.CPU.Usage.PerCPU)
	}
	// Without a previous sample (one-shot, or a container that just
	// started) PreCPU is zero and the delta would be "since boot".
	if r.PreCPU.System > 0 && sysDelta > 0 && cpuDelta >= 0 && cpus > 0 {
		s.CPUPercent = cpuDelta / sysDelta * float64(cpus) * 100
		s.CPUKnown = true
	}

	// Page cache can be dropped at any time, so like `docker stats` it is
	// not counted. cgroup v1 reports both total_inactive_file (the whole
	// hierarchy, the one to use) and inactive_file (this cgroup alone), so
	// v1's key is checked first; v2 has only inactive_file.
	s.MemUsage = r.Memory.Usage
	if v, ok := r.Memory.Stats["total_inactive_file"]; ok {
		if v < s.MemUsage {
			s.MemUsage -= v
		}
	} else if v, ok := r.Memory.Stats["inactive_file"]; ok && v < s.MemUsage {
		s.MemUsage -= v
	}
	s.MemLimit = r.Memory.Limit
	if s.MemLimit > 0 {
		s.MemPercent = float64(s.MemUsage) / float64(s.MemLimit) * 100
	}
	return s
}
