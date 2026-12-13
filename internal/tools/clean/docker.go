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

// Docker action IDs. Docker needs access to its socket, not root.
const (
	idDockerContainers = "clean.docker.containers"
	idDockerImages     = "clean.docker.images"
	idDockerBuildCache = "clean.docker.build-cache"
	idDockerVolumes    = "clean.docker.volumes"
)

// docker plans prunes from the daemon's own disk usage report.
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

	r := du.Reclaimable()
	var actions []confirm.Action
	if r.StoppedContainers > 0 {
		actions = append(actions, confirm.Action{
			ID: idDockerContainers, Kind: confirm.KindExec, Target: "docker container prune",
			Description: fmt.Sprintf("Remove %d stopped docker container(s)", r.StoppedContainers),
			Bytes:       r.ContainersBytes,
		})
	}
	if r.DanglingImages > 0 {
		actions = append(actions, confirm.Action{
			ID: idDockerImages, Kind: confirm.KindExec, Target: "docker image prune",
			Description: fmt.Sprintf("Remove %d dangling (untagged, unused) docker image(s)", r.DanglingImages),
			Bytes:       r.DanglingImagesBytes,
		})
	}
	if r.BuildCacheRecords > 0 {
		actions = append(actions, confirm.Action{
			ID: idDockerBuildCache, Kind: confirm.KindExec, Target: "docker builder prune",
			Description: "Remove unused docker build cache (frees up to the size shown)",
			Bytes:       r.BuildCacheBytes,
		})
	}
	if b.o.DockerVolumes && r.UnusedVolumes > 0 {
		actions = append(actions, confirm.Action{
			ID: idDockerVolumes, Kind: confirm.KindExec, Target: "docker volume prune",
			// Docker 23+ prunes only anonymous volumes by default; named
			// ones (databases...) are kept, hence "up to".
			Description: fmt.Sprintf("Remove unused docker volumes (%d unused; Docker 23+ keeps named volumes; frees up to the size shown)", r.UnusedVolumes),
			Bytes:       r.UnusedVolumesBytes,
		})
	}

	p := newPlanned(CatDocker, actions)
	p.summary.Detail = dockerDetail(r, b.o.DockerVolumes)
	return p
}

// dockerDetail is a one-line breakdown, e.g. for `tw disk`.
func dockerDetail(r dockerx.Reclaimable, volumes bool) string {
	parts := []string{
		"dangling images " + units.FormatSize(r.DanglingImagesBytes),
		"stopped containers " + units.FormatSize(r.ContainersBytes),
		"build cache " + units.FormatSize(r.BuildCacheBytes),
	}
	v := "unused volumes " + units.FormatSize(r.UnusedVolumesBytes)
	if !volumes {
		v += " (opt-in: clean.docker_volumes)"
	}
	return strings.Join(append(parts, v), ", ")
}
