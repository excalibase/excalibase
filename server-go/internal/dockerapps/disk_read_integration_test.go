//go:build integration

package dockerapps

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// A held backup of an app's disk is read through the real engine and the real engine proxy: the tar holds what the
// app wrote, and the proxy admitted every call, the archive read among them.
func TestRealEngineStreamsAnAppDiskAsATar(t *testing.T) {
	rig := newRealRig(t)
	ctx := context.Background()
	app := rig.itApp("held")
	if err := rig.rt.CreateAppDisk(ctx, rig.db, app, "", k8s.DiskJobOptions{Timeout: time.Minute}); err != nil {
		t.Fatal(err)
	}
	rig.writeToDisk(rig.rt.diskVolume(app.ID, 0), "echo hello > /disk/note.txt && mkdir /disk/sub && echo rows > /disk/sub/data.db")

	// A reader a stopped run left on the host is not this backup's.
	stopped, err := rig.direct.ContainerCreate(ctx, &container.Config{Image: itBusybox,
		Labels: map[string]string{labelManaged: "true", labelComponent: componentDiskTool}}, &container.HostConfig{}, nil, nil, rig.prefix+"-stopped-reader")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rig.direct.ContainerRemove(ctx, stopped.ID, container.RemoveOptions{Force: true}) })

	var archive bytes.Buffer
	if err := rig.rt.StreamAppDisk(ctx, rig.db, app.ID, *app.Disk, &archive); err != nil {
		t.Fatal(err)
	}
	files := tarFiles(t, archive.Bytes())
	if files["./note.txt"] != "hello\n" || files["./sub/data.db"] != "rows\n" {
		t.Fatalf("the files of the disk, relative to its root: %v", files)
	}
	left, err := rig.direct.ContainerList(ctx, container.ListOptions{All: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range left {
		if c.Labels[labelComponent] == componentDiskTool && c.Labels[labelProject] == rig.project {
			t.Fatalf("the reader container %v is left behind", c.Names)
		}
	}
}

// writeToDisk runs script in a container that mounts the volume at /disk, as the app did.
func (r *realRig) writeToDisk(volumeName, script string) {
	r.t.Helper()
	ctx := context.Background()
	writer, err := r.direct.ContainerCreate(ctx, &container.Config{Image: itBusybox, Cmd: []string{"sh", "-c", script}},
		&container.HostConfig{Mounts: []mount.Mount{{Type: mount.TypeVolume, Source: volumeName, Target: "/disk"}}}, nil, nil, r.prefix+"-writer")
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = r.direct.ContainerRemove(ctx, writer.ID, container.RemoveOptions{Force: true}) })
	if err := r.direct.ContainerStart(ctx, writer.ID, container.StartOptions{}); err != nil {
		r.t.Fatal(err)
	}
	waited, errs := r.direct.ContainerWait(ctx, writer.ID, container.WaitConditionNotRunning)
	select {
	case status := <-waited:
		if status.StatusCode != 0 {
			r.t.Fatalf("the writer exited %d", status.StatusCode)
		}
	case err := <-errs:
		r.t.Fatal(err)
	}
}
