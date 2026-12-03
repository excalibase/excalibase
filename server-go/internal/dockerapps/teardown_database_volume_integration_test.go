//go:build integration

package dockerapps

import (
	"context"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/volume"
)

// A MySQL project's data volume carries the project label and the apps' volume prefix. The apps' teardown runs
// while the database's container holds it, and must leave it: the database's own deletion removes it after the container.
func TestRealEngineTeardownLeavesTheDatabasesVolumeForItsOwnDeletion(t *testing.T) {
	rig := newRealRig(t)
	ctx := context.Background()
	name := rig.prefix + "-vol-proj-it-mysql"
	if _, err := rig.direct.VolumeCreate(ctx, volume.CreateOptions{Name: name, Labels: map[string]string{labelManaged: "true", labelProject: "proj-it"}}); err != nil {
		t.Fatal(err)
	}
	holder := rig.prefix + "-mysql"
	created, err := rig.direct.ContainerCreate(ctx, &container.Config{Image: itBusybox, Cmd: []string{"sleep", "3600"}, Labels: map[string]string{labelManaged: "true", labelProject: "proj-it"}},
		&container.HostConfig{Mounts: []mount.Mount{{Type: mount.TypeVolume, Source: name, Target: "/var/lib/mysql"}}}, nil, nil, holder)
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.direct.ContainerStart(ctx, created.ID, container.StartOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := rig.rt.TeardownProject(ctx, "proj-it", rig.db); err != nil {
		t.Fatalf("the teardown stopped on the database's volume: %v", err)
	}
	if _, err := rig.direct.VolumeInspect(ctx, name); err != nil {
		t.Fatalf("the teardown took the database's volume: %v", err)
	}
	// What the database's own deletion does next: its container first, then its volume.
	if err := rig.direct.ContainerRemove(ctx, holder, container.RemoveOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	if err := rig.direct.VolumeRemove(ctx, name, false); err != nil {
		t.Fatalf("the volume could not be removed after its container: %v", err)
	}
}
