package dockerapps

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/docker/docker/api/types/mount"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// diskReadPath is the disk's whole content: "/." takes the files, not the directory itself, so a tar's entries are
// relative to the disk's root.
const (
	diskReadMount = "/disk"
	diskReadPath  = diskReadMount + "/."
)

// AppDiskExists says whether the app's current volume has been made.
func (r *Runtime) AppDiskExists(ctx context.Context, _, appID string, disk apphost.AppDisk) (bool, error) {
	err := r.requireVolume(ctx, r.diskVolume(appID, disk.Generation))
	if errors.Is(err, k8s.ErrAppDiskNotCreated) {
		return false, nil
	}
	return err == nil, err
}

// StreamAppDisk writes the app's disk as one tar into dst for a held backup (EXC-944). It reads through the engine's
// archive call on a tool container that mounts the volume read-only and is never started, so no command runs in a container
// the customer's files are in: the engine proxy's exec rules stay as they are. The app must be stopped.
func (r *Runtime) StreamAppDisk(ctx context.Context, namespace, appID string, disk apphost.AppDisk, dst io.Writer) error {
	project, err := r.opts.Projects.ProjectOf(namespace)
	if err != nil {
		return fmt.Errorf("read the scope of %s to read its disk: %w", namespace, err)
	}
	name := r.diskVolume(appID, disk.Generation)
	if err := r.requireVolume(ctx, name); err != nil {
		return err
	}
	userns, err := r.recordedUserns(project, appID)
	if err != nil {
		return err
	}
	tool := toolContainer{name: "excalibase-app-disk-read-" + shortHash(fmt.Sprint(time.Now().UnixNano(), name), 12), network: "none",
		owner: diskOwner(project, appID), userns: userns}
	id, err := r.createTool(ctx, tool, []string{"true"}, []mount.Mount{{Type: mount.TypeVolume, Source: name, Target: diskReadMount, ReadOnly: true}})
	if err != nil {
		return err
	}
	defer func() { _ = r.remove(context.WithoutCancel(ctx), id) }()
	archive, _, err := r.engine.CopyFromContainer(ctx, id, diskReadPath)
	if err != nil {
		return fmt.Errorf("%w: read the disk %s: %w", k8s.ErrAppDiskJob, name, err)
	}
	defer archive.Close()
	if _, err := io.Copy(dst, archive); err != nil {
		return fmt.Errorf("%w: copy the disk %s: %w", k8s.ErrAppDiskJob, name, err)
	}
	return nil
}
