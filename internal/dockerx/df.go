package dockerx

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// DiskUsage is the subset of GET /system/df that `tw clean` and `tw disk`
// need. Field names mirror Docker's JSON.
type DiskUsage struct {
	// LayersSize is the disk all images take, shared layers counted once
	// (summing ImageUsage.Size would count them once per image).
	LayersSize int64             `json:"LayersSize"`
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

// Reclaimable summarizes what `tw clean` could free. Sizes are estimates:
// Docker itself decides what a removal frees.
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

// Reclaimable computes what removing the stopped containers and dangling
// images would roughly free, and reports unused build cache and volumes
// (which tw never removes).
func (u DiskUsage) Reclaimable() Reclaimable {
	var r Reclaimable
	for _, img := range u.DanglingImages() {
		r.DanglingImages++
		r.DanglingImagesBytes += img.ReclaimableBytes()
	}
	for _, c := range u.StoppedContainers() {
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

// DanglingImages are the untagged images no container uses.
func (u DiskUsage) DanglingImages() []ImageUsage {
	var out []ImageUsage
	for _, img := range u.Images {
		if img.Dangling() {
			out = append(out, img)
		}
	}
	return out
}

// StoppedContainers are the containers that are not running, paused or
// restarting.
func (u DiskUsage) StoppedContainers() []ContainerUsage {
	var out []ContainerUsage
	for _, c := range u.Containers {
		if c.Stopped() {
			out = append(out, c)
		}
	}
	return out
}

// Dangling reports whether the image is untagged and unused.
func (img ImageUsage) Dangling() bool {
	return untagged(img.RepoTags) && img.Containers <= 0
}

// ReclaimableBytes is the image size minus layers shared with other images.
func (img ImageUsage) ReclaimableBytes() int64 {
	return img.Size - max(img.SharedSize, 0)
}

// Stopped reports whether the container is not running, paused or restarting.
func (c ContainerUsage) Stopped() bool {
	switch c.State {
	case "running", "paused", "restarting", "removing":
		return false
	}
	return true
}

// Name is the container's first name without the leading slash.
func (c ContainerUsage) Name() string {
	if len(c.Names) == 0 {
		return ""
	}
	return strings.TrimPrefix(c.Names[0], "/")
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

// idPattern is what a container or image ID looks like ("sha256:" plus hex
// for images). IDs come from plans, which are JSON and may come back from
// outside, so anything else is refused before it reaches a URL path.
var idPattern = regexp.MustCompile(`^(sha256:)?[0-9a-f]{12,64}$`)

// RemoveContainer deletes one container by ID (docker rm, without --force or
// --volumes). The daemon refuses a running container.
func (c *Client) RemoveContainer(ctx context.Context, id string) error {
	if !idPattern.MatchString(id) {
		return fmt.Errorf("refusing to remove container %q: not a docker ID", id)
	}
	return c.doWith(ctx, c.slow(), http.MethodDelete, "/containers/"+id, nil, nil)
}

// RemoveImage deletes one image by ID (docker rmi, without --force). noprune
// keeps its untagged parent images, which were not in the preview. The
// daemon refuses an image a container uses.
func (c *Client) RemoveImage(ctx context.Context, id string) error {
	if !idPattern.MatchString(id) {
		return fmt.Errorf("refusing to remove image %q: not a docker ID", id)
	}
	return c.doWith(ctx, c.slow(), http.MethodDelete, "/images/"+id, url.Values{"noprune": {"1"}}, nil)
}
