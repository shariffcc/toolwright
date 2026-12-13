package clean

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/shariffcc/toolwright/internal/apperr"
	"github.com/shariffcc/toolwright/internal/confirm"
	"github.com/shariffcc/toolwright/internal/dockerx"
	"github.com/shariffcc/toolwright/internal/units"
)

// Docker action ID prefixes; each action removes exactly one container or
// image, named by its full ID in Target. Docker needs access to its socket,
// not root.
//
// tw never calls the daemon's prune endpoints: a prune removes whatever
// matches when it runs, which may be more than the preview showed. Build
// cache and volumes have no per-item removal outside prune, so they are
// reported with a hint and left to the user.
const (
	dockerContainerPrefix = "clean.docker.container."
	dockerImagePrefix     = "clean.docker.image."
)

// shortID is the 12-character form docker shows, without "sha256:".
func shortID(id string) string {
	id = strings.TrimPrefix(id, "sha256:")
	if len(id) > 12 {
		id = id[:12]
	}
	return id
}

func containerActionID(id string) string { return dockerContainerPrefix + shortID(id) }
func imageActionID(id string) string     { return dockerImagePrefix + shortID(id) }

// dockerActions lists one removal per stopped container and dangling image.
func dockerActions(du dockerx.DiskUsage) []confirm.Action {
	var actions []confirm.Action
	for _, c := range du.StoppedContainers() {
		what := "docker container"
		if n := c.Name(); n != "" {
			what += " " + n
		}
		actions = append(actions, confirm.Action{
			ID: containerActionID(c.ID), Kind: confirm.KindDelete, Target: c.ID,
			Description: fmt.Sprintf("Remove stopped %s (%s)", what, c.State),
			Bytes:       max(c.SizeRw, 0),
		})
	}
	for _, img := range du.DanglingImages() {
		actions = append(actions, confirm.Action{
			ID: imageActionID(img.ID), Kind: confirm.KindDelete, Target: img.ID,
			Description: "Remove dangling (untagged, unused) docker image",
			Bytes:       img.ReclaimableBytes(),
		})
	}
	return actions
}

// docker plans removals from the daemon's own disk usage report.
func (b *builder) docker(ctx context.Context) planned {
	if b.d.Docker == nil {
		return planned{summary: CategorySummary{Name: CatDocker, ActionIDs: []string{}, Skipped: "docker not checked"}}
	}
	du, err := b.d.Docker.DiskUsage(ctx)
	switch {
	case errors.Is(err, dockerx.ErrUnavailable):
		return skipped(CatDocker, "docker is not installed or not running")
	case apperr.CodeOf(err) == apperr.CodePermissionDenied:
		return skipped(CatDocker, "no access to the docker socket (add yourself to the docker group)")
	case err != nil:
		return skipped(CatDocker, err.Error())
	}

	p := newPlanned(CatDocker, dockerActions(du))
	p.summary.Detail = dockerDetail(du.Reclaimable())
	return p
}

// dockerDetail is a one-line breakdown, e.g. for `tw disk`. Build cache and
// volumes are only reported, with the docker command that frees them.
func dockerDetail(r dockerx.Reclaimable) string {
	return strings.Join([]string{
		"dangling images " + units.FormatSize(r.DanglingImagesBytes),
		"stopped containers " + units.FormatSize(r.ContainersBytes),
		"build cache " + units.FormatSize(r.BuildCacheBytes) + " (not removed: run `docker builder prune`)",
		"unused volumes " + units.FormatSize(r.UnusedVolumesBytes) + " (not removed: check `docker volume ls`)",
	}, ", ")
}
