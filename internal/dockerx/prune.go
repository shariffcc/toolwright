package dockerx

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// DiskUsage is the subset of GET /system/df that `tw clean` and `tw disk`
// need. Field names mirror Docker's JSON.
type DiskUsage struct {
	Images     []ImageUsage      `json:"Images"`
	Containers []ContainerUsage  `json:"Containers"`
	Volumes    []VolumeUsage     `json:"Volumes"`
	BuildCache []BuildCacheUsage `json:"BuildCache"`
}

// ImageUsage is one image in DiskUsage.
type ImageUsage struct {
	ID         string   `json:"Id"`
	RepoTags   []string `json:"RepoTags"`
	Size       int64    `json:"Size"`
	SharedSize int64    `json:"SharedSize"` // -1 when not computed
	Containers int64    `json:"Containers"` // containers using it; -1 when not computed
}

// ContainerUsage is one container in DiskUsage.
type ContainerUsage struct {
	ID     string   `json:"Id"`
	Names  []string `json:"Names"`
	State  string   `json:"State"`  // running, exited, created, paused, dead...
	SizeRw int64    `json:"SizeRw"` // bytes in the container's writable layer
}

// VolumeUsage is one volume in DiskUsage.
type VolumeUsage struct {
	Name      string `json:"Name"`
	UsageData *struct {
		Size     int64 `json:"Size"`     // -1 when not computed
		RefCount int64 `json:"RefCount"` // containers using it
	} `json:"UsageData"`
}

// BuildCacheUsage is one build cache record in DiskUsage.
type BuildCacheUsage struct {
	ID     string `json:"ID"`
	Size   int64  `json:"Size"`
	InUse  bool   `json:"InUse"`
	Shared bool   `json:"Shared"`
}

// Reclaimable summarizes what the prune calls would remove. Sizes are
// estimates: Docker itself decides at prune time.
type Reclaimable struct {
	DanglingImages      int   `json:"dangling_images"`
	DanglingImagesBytes int64 `json:"dangling_images_bytes"`
	StoppedContainers   int   `json:"stopped_containers"`
	ContainersBytes     int64 `json:"stopped_containers_bytes"`
	BuildCacheRecords   int   `json:"build_cache_records"`
	BuildCacheBytes     int64 `json:"build_cache_bytes"`
	UnusedVolumes       int   `json:"unused_volumes"`
	UnusedVolumesBytes  int64 `json:"unused_volumes_bytes"`
}

// Reclaimable computes what pruning would roughly free.
func (u DiskUsage) Reclaimable() Reclaimable {
	var r Reclaimable
	for _, img := range u.Images {
		// Dangling = untagged and unused: exactly what PruneImages(true) removes.
		if !untagged(img.RepoTags) || img.Containers > 0 {
			continue
		}
		r.DanglingImages++
		r.DanglingImagesBytes += img.Size - max(img.SharedSize, 0) // shared layers stay
	}
	for _, c := range u.Containers {
		if c.State == "running" || c.State == "paused" || c.State == "restarting" {
			continue
		}
		r.StoppedContainers++
		r.ContainersBytes += max(c.SizeRw, 0)
	}
	for _, b := range u.BuildCache {
		if b.InUse || b.Shared {
			continue
		}
		r.BuildCacheRecords++
		r.BuildCacheBytes += b.Size
	}
	for _, v := range u.Volumes {
		if v.UsageData == nil || v.UsageData.RefCount > 0 {
			continue
		}
		r.UnusedVolumes++
		r.UnusedVolumesBytes += max(v.UsageData.Size, 0)
	}
	return r
}

// untagged reports whether an image has no real tag.
func untagged(tags []string) bool {
	for _, t := range tags {
		if t != "<none>:<none>" {
			return false
		}
	}
	return true
}

// DiskUsage returns GET /system/df.
func (c *Client) DiskUsage(ctx context.Context) (DiskUsage, error) {
	var u DiskUsage
	// On hosts with many images this takes longer than the client's default
	// timeout, so it uses the no-timeout client and relies on ctx.
	err := c.doWith(ctx, c.slow(), http.MethodGet, "/system/df", nil, &u)
	return u, err
}

// pruneReport is the part of every prune response Toolwright uses.
type pruneReport struct {
	SpaceReclaimed int64 `json:"SpaceReclaimed"`
}

// prune POSTs to a prune endpoint and returns the bytes Docker reclaimed.
func (c *Client) prune(ctx context.Context, path string, query url.Values) (int64, error) {
	var rep pruneReport
	// Prunes can take minutes on a big cache, longer than the client's
	// default timeout, so they use the no-timeout client and rely on ctx
	// (Ctrl-C) to stop.
	err := c.doWith(ctx, c.slow(), http.MethodPost, path, query, &rep)
	return rep.SpaceReclaimed, err
}

// PruneContainers removes all stopped containers (docker container prune).
func (c *Client) PruneContainers(ctx context.Context) (int64, error) {
	return c.prune(ctx, "/containers/prune", nil)
}

// PruneImages removes unused images. With danglingOnly it removes only
// untagged ones (docker image prune); otherwise every image without a
// container (docker image prune -a).
func (c *Client) PruneImages(ctx context.Context, danglingOnly bool) (int64, error) {
	filter := `{"dangling":["false"]}`
	if danglingOnly {
		filter = `{"dangling":["true"]}`
	}
	return c.prune(ctx, "/images/prune", url.Values{"filters": {filter}})
}

// PruneBuildCache removes unused build cache (docker builder prune).
func (c *Client) PruneBuildCache(ctx context.Context) (int64, error) {
	return c.prune(ctx, "/build/prune", nil)
}

// PruneVolumes removes unused volumes (docker volume prune). Since API 1.42
// (Docker 23) the daemon removes only anonymous volumes by default; named
// volumes, which usually hold real data, are kept. Toolwright keeps that
// default and never asks for all volumes.
//
// Older daemons (API < 1.42, e.g. docker.io 20.10 in Debian 12) delete
// named volumes too, so PruneVolumes refuses to run against them.
func (c *Client) PruneVolumes(ctx context.Context) (int64, error) {
	v, err := c.Version(ctx)
	if err != nil {
		return 0, err
	}
	if !apiAtLeast(v.APIVersion, 1, 42) {
		return 0, fmt.Errorf("docker API %s is older than 1.42: volume prune would also delete named volumes, refusing (use `docker volume rm` yourself)", v.APIVersion)
	}
	return c.prune(ctx, "/volumes/prune", nil)
}

// apiAtLeast compares a docker API version like "1.41" with major.minor.
// An unparsable version counts as too old (fail closed).
func apiAtLeast(v string, major, minor int) bool {
	maj, min, ok := strings.Cut(v, ".")
	if !ok {
		return false
	}
	ma, err1 := strconv.Atoi(maj)
	mi, err2 := strconv.Atoi(min)
	if err1 != nil || err2 != nil {
		return false
	}
	return ma > major || (ma == major && mi >= minor)
}
