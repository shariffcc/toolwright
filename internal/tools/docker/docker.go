// Package docker reports on the local Docker daemon: containers with their
// health and resource use, images, volumes, networks and disk usage.
// Read-only.
package docker

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/shariffcc/toolwright/internal/dockerx"
	"github.com/shariffcc/toolwright/internal/platform"
)

// Bounds for the per-container calls and /system/df, which can be slow on
// hosts with many images or volumes.
const (
	InspectConcurrency = 8
	InspectTimeout     = 10 * time.Second
	DiskUsageTimeout   = 15 * time.Second
)

// Problems a container can have.
const (
	ProblemUnhealthy  = "unhealthy"
	ProblemRestarting = "restarting"
	ProblemExited     = "exited"     // stopped with a non-zero exit code
	ProblemOOMKilled  = "oom_killed" // stopped by the kernel's out-of-memory killer
	ProblemDead       = "dead"
)

// Daemon is the part of dockerx.Client the tool uses.
type Daemon interface {
	Containers(ctx context.Context, all bool) ([]dockerx.Container, error)
	Inspect(ctx context.Context, id string) (dockerx.ContainerDetails, error)
	StatsAll(ctx context.Context, ids []string) []dockerx.StatsResult
	DiskUsage(ctx context.Context) (dockerx.DiskUsage, error)
	Networks(ctx context.Context) ([]dockerx.Network, error)
}

// Container is one container.
type Container struct {
	ID        string                  `json:"id"`
	Name      string                  `json:"name"`
	Image     string                  `json:"image"`
	State     string                  `json:"state"`  // running, exited, restarting, paused, created, dead
	Status    string                  `json:"status"` // the daemon's text, e.g. "Up 2 hours (healthy)"
	Health    string                  `json:"health"` // healthy, unhealthy, starting, or "" without a healthcheck
	Restarts  int                     `json:"restarts"`
	ExitCode  int                     `json:"exit_code"`
	OOMKilled bool                    `json:"oom_killed"`
	Ports     []dockerx.ContainerPort `json:"ports"`
	Stats     *dockerx.Stats          `json:"stats"`     // null unless running and sampled
	LogBytes  *int64                  `json:"log_bytes"` // null when unknown (no json-file log, or needs root)
	// LogNeedsRoot is true when the log file exists but only root can see it.
	LogNeedsRoot bool   `json:"log_needs_root"`
	Problem      string `json:"problem,omitempty"`
}

// Images sums up the images.
type Images struct {
	Count         int   `json:"count"`
	Dangling      int   `json:"dangling"` // untagged and unused
	DanglingBytes int64 `json:"dangling_bytes"`
}

// Volumes sums up the volumes.
type Volumes struct {
	Count       int   `json:"count"`
	Unused      int   `json:"unused"` // no container refers to them
	UnusedBytes int64 `json:"unused_bytes"`
}

// Disk is the disk Docker uses, by category (`docker system df`).
type Disk struct {
	ImagesBytes     int64 `json:"images_bytes"` // shared layers counted once
	ContainersBytes int64 `json:"containers_bytes"`
	VolumesBytes    int64 `json:"volumes_bytes"`
	BuildCacheBytes int64 `json:"build_cache_bytes"`
}

// Report is the result of `tw docker`.
type Report struct {
	Available  bool              `json:"available"` // false without a Docker socket
	Containers []Container       `json:"containers"`
	Running    int               `json:"running"`
	Problems   int               `json:"problems"`
	Images     Images            `json:"images"`
	Volumes    Volumes           `json:"volumes"`
	Networks   []dockerx.Network `json:"networks"`
	Disk       *Disk             `json:"disk"` // null when /system/df failed or timed out
}

// Deps is how the tool reaches the daemon and the log files.
type Deps struct {
	Daemon Daemon
	FS     platform.FS
}

// Run collects the report. Without a Docker socket it returns a warning
// and an unavailable report; no access to the socket is an error.
func Run(ctx context.Context, d Deps) (Report, []string, error) {
	rep := Report{Containers: []Container{}, Networks: []dockerx.Network{}}
	list, err := d.Daemon.Containers(ctx, true)
	if errors.Is(err, dockerx.ErrUnavailable) {
		return rep, []string{"docker skipped: " + err.Error()}, nil
	}
	if err != nil {
		return rep, nil, err
	}
	rep.Available = true

	var running []string
	for _, c := range list {
		if c.State == "running" {
			running = append(running, c.ID)
		}
	}

	// The four parts are independent: ask for them at the same time, so the
	// whole report takes about as long as the ~1 s stats sample.
	var (
		details  map[string]dockerx.ContainerDetails
		stats    []dockerx.StatsResult
		df       dockerx.DiskUsage
		dfErr    error
		networks []dockerx.Network
		netErr   error
		inspErrs int
	)
	var wg sync.WaitGroup
	wg.Go(func() { details, inspErrs = inspectAll(ctx, d.Daemon, list) })
	wg.Go(func() { stats = d.Daemon.StatsAll(ctx, running) })
	wg.Go(func() {
		dctx, cancel := context.WithTimeout(ctx, DiskUsageTimeout)
		defer cancel()
		df, dfErr = d.Daemon.DiskUsage(dctx)
	})
	wg.Go(func() { networks, netErr = d.Daemon.Networks(ctx) })
	wg.Wait()

	var warnings []string
	if inspErrs > 0 {
		warnings = append(warnings, fmt.Sprintf("details (health, restarts, logs) unavailable for %d container(s)", inspErrs))
	}
	byID := make(map[string]*dockerx.Stats, len(stats))
	statErrs := 0
	for i := range stats {
		if stats[i].Err != nil {
			statErrs++
			continue
		}
		byID[stats[i].ID] = &stats[i].Stats
	}
	if statErrs > 0 {
		warnings = append(warnings, fmt.Sprintf("CPU and memory unavailable for %d running container(s)", statErrs))
	}

	logsNeedRoot := false
	for _, c := range list {
		ct := Container{
			ID: c.ID, Name: c.Name, Image: c.Image, State: c.State, Status: c.Status,
			Ports: c.Ports, Stats: byID[c.ID],
		}
		if det, ok := details[c.ID]; ok {
			ct.Health, ct.Restarts, ct.ExitCode, ct.OOMKilled = det.Health, det.RestartCount, det.ExitCode, det.OOMKilled
			ct.LogBytes, ct.LogNeedsRoot = logSize(d.FS, det.LogPath)
			logsNeedRoot = logsNeedRoot || ct.LogNeedsRoot
		}
		ct.Problem = problem(ct)
		if ct.State == "running" {
			rep.Running++
		}
		if ct.Problem != "" {
			rep.Problems++
		}
		rep.Containers = append(rep.Containers, ct)
	}
	if logsNeedRoot {
		warnings = append(warnings, "container log sizes need root: run with sudo to see them")
	}
	// Problems first, then running, then by name.
	slices.SortStableFunc(rep.Containers, func(a, b Container) int {
		if (a.Problem != "") != (b.Problem != "") {
			return boolFirst(a.Problem != "")
		}
		if (a.State == "running") != (b.State == "running") {
			return boolFirst(a.State == "running")
		}
		return strings.Compare(a.Name, b.Name)
	})

	if dfErr != nil {
		warnings = append(warnings, "disk usage unavailable: "+dfErr.Error())
	} else {
		rep.Images, rep.Volumes, rep.Disk = summarize(df)
	}
	if netErr != nil {
		warnings = append(warnings, "networks unavailable: "+netErr.Error())
	} else if networks != nil {
		rep.Networks = networks
	}
	return rep, warnings, nil
}

// inspectAll inspects every container, a few at a time and within
// InspectTimeout overall. It returns the details it got and how many
// containers failed.
func inspectAll(ctx context.Context, d Daemon, list []dockerx.Container) (map[string]dockerx.ContainerDetails, int) {
	ctx, cancel := context.WithTimeout(ctx, InspectTimeout)
	defer cancel()
	results := make([]*dockerx.ContainerDetails, len(list))
	var g errgroup.Group
	g.SetLimit(InspectConcurrency)
	for i, c := range list {
		g.Go(func() error {
			if det, err := d.Inspect(ctx, c.ID); err == nil {
				results[i] = &det
			}
			return nil // one container's error must not stop the others
		})
	}
	_ = g.Wait()
	out := make(map[string]dockerx.ContainerDetails, len(list))
	failed := 0
	for i, r := range results {
		if r == nil {
			failed++
			continue
		}
		out[list[i].ID] = *r
	}
	return out, failed
}

// logSize stats a container's json-file log. /var/lib/docker is readable
// only by root, so for other users denied is true.
func logSize(fsys platform.FS, path string) (size *int64, denied bool) {
	if path == "" {
		return nil, false // another log driver: no file on this host
	}
	// Lstat, and only a regular file: under sudo, Stat would follow a
	// symlink planted in the container's directory to any file.
	info, err := fsys.Lstat(path)
	if err != nil {
		return nil, errors.Is(err, fs.ErrPermission)
	}
	if !info.Mode().IsRegular() {
		return nil, false
	}
	n := info.Size()
	return &n, false
}

func problem(c Container) string {
	switch {
	case c.Health == "unhealthy":
		return ProblemUnhealthy
	case c.State == "restarting":
		return ProblemRestarting
	case c.State == "dead":
		return ProblemDead
	case c.State == "exited" && c.OOMKilled:
		return ProblemOOMKilled
	case c.State == "exited" && c.ExitCode != 0:
		return ProblemExited
	}
	return ""
}

func summarize(df dockerx.DiskUsage) (Images, Volumes, *Disk) {
	r := df.Reclaimable()
	imgs := Images{Count: len(df.Images), Dangling: r.DanglingImages, DanglingBytes: r.DanglingImagesBytes}
	vols := Volumes{Count: len(df.Volumes), Unused: r.UnusedVolumes, UnusedBytes: r.UnusedVolumesBytes}
	disk := &Disk{ImagesBytes: df.LayersSize}
	for _, c := range df.Containers {
		disk.ContainersBytes += c.SizeRw
	}
	for _, v := range df.Volumes {
		if v.UsageData != nil && v.UsageData.Size > 0 {
			disk.VolumesBytes += v.UsageData.Size
		}
	}
	for _, b := range df.BuildCache {
		if !b.Shared { // shared records are counted in another record too
			disk.BuildCacheBytes += b.Size
		}
	}
	return imgs, vols, disk
}

func boolFirst(a bool) int {
	if a {
		return -1
	}
	return 1
}
