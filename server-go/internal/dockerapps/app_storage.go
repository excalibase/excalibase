package dockerapps

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strconv"

	"github.com/docker/docker/api/types/container"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

const (
	tmpPath = "/tmp"
	// DefaultLogMaxSize and DefaultLogMaxFiles cap one app container's log at size x files:
	// 5m x 3 is 15 MiB, so a hundred apps hold at most 1.5 GiB of log between them.
	DefaultLogMaxSize  = "5m"
	DefaultLogMaxFiles = 3
	// scratchOptions: in memory, so no disk and no storage engine is involved and the kernel
	// refuses writes past the size. exec, because runtimes unpack and run native helpers from
	// there (sqlite-jdbc, Netty); nosuid and nodev stay.
	scratchOptions = "rw,exec,nosuid,nodev"
	// systemScratchOptions: the same, but noexec. Stock web servers only write cache, pid and
	// socket files under /var/cache and /var/run, so a binary an app downloads there cannot be run.
	systemScratchOptions = "rw,noexec,nosuid,nodev"
)

// scratchMounts are the only writable places an app has besides its disk: /tmp, the system paths (/var/cache, /var/cache/nginx, /var/run) and any VOLUME
// the image declares, which the engine would otherwise make an anonymous, uncapped host volume.
// All of them are tmpfs, charged to the container's memory limit, so together they get one
// share of it (the operator's percentage): an eighth for each cache path, 1 MiB for /var/run, the rest split evenly. A path the app's own disk covers keeps the disk.
func (r *Runtime) scratchMounts(spec containerSpec, imageVolumes []string) (map[string]string, error) {
	paths := []string{}
	for _, declared := range imageVolumes {
		cleaned := path.Clean("/" + declared)
		if cleaned == tmpPath || apphost.IsSystemScratchPath(cleaned) || cleaned == "/"+probeDir || cleaned == spec.DiskMountPath || slices.Contains(paths, cleaned) {
			continue
		}
		paths = append(paths, cleaned)
	}
	slices.Sort(paths)
	budget := spec.MemoryBytes * int64(r.opts.TmpPercent) / 100
	system, each := apphost.ScratchSizes(budget, len(paths))
	// size=0 means unlimited to tmpfs, so no memory limit, or a share that rounds to nothing, is refused.
	if each < 1 {
		return nil, domain.Refuse(ErrUnsupportedWorkload, "%d%% of the %d byte memory limit leaves no room for /tmp, the system paths and %d image volumes",
			r.opts.TmpPercent, spec.MemoryBytes, len(paths))
	}
	size := ",size=" + strconv.FormatInt(each, 10)
	mounts := map[string]string{tmpPath: scratchOptions + ",mode=1777" + size}
	for _, systemPath := range apphost.SystemScratchPaths {
		mounts[systemPath] = systemScratchOptions + ",mode=1777,size=" + strconv.FormatInt(apphost.SystemScratchSize(systemPath, system), 10)
	}
	for _, volumePath := range paths {
		mounts[volumePath] = scratchOptions + size
		// Podman copies the image's files up into the tmpfs; Docker rejects the option, and its tmpfs starts empty.
		if r.opts.TmpCopyUp {
			mounts[volumePath] += ",tmpcopyup"
		}
	}
	return mounts, nil
}

// imageVolumes are the VOLUME paths the image declares. An image the engine cannot describe
// is refused: its volumes would be unknown, and so uncapped.
func (r *Runtime) imageVolumes(ctx context.Context, ref string) ([]string, error) {
	inspect, err := r.engine.ImageInspect(ctx, ref)
	if err != nil {
		return nil, fmt.Errorf("read the volumes %s declares: %w", ref, err)
	}
	if inspect.Config == nil {
		return nil, nil
	}
	paths := make([]string, 0, len(inspect.Config.Volumes))
	for declared := range inspect.Config.Volumes {
		paths = append(paths, declared)
	}
	slices.Sort(paths)
	return paths, nil
}

// imagePorts are the ports the image names; an image the engine cannot describe names none.
func (r *Runtime) imagePorts(ctx context.Context, ref string) []int32 {
	inspect, err := r.engine.ImageInspect(ctx, ref)
	if err != nil || inspect.Config == nil {
		return nil
	}
	return apphost.ExposedPorts(inspect.Config.ExposedPorts)
}

// logConfig rotates each app container's log, so what an app prints cannot fill the host's disk.
func (r *Runtime) logConfig() container.LogConfig {
	return container.LogConfig{Type: "json-file", Config: map[string]string{
		"max-size": r.opts.LogMaxSize, "max-file": strconv.Itoa(r.opts.LogMaxFiles),
	}}
}
