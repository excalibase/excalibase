package dockerapps

import (
	"context"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
)

// EXC-682 labelled a MySQL project's data volume with the project, under the same volume prefix as app disks.
// A project's teardown removes app disks only: the database's volume goes with the database, after its container.

const mysqlVolume = "excalibase-vol-proj-abc-mysql"

func databaseVolumeLabels() map[string]string {
	return map[string]string{labelManaged: "true", labelProject: testProject}
}

func TestTeardownProjectKeepsTheDatabasesOwnVolume(t *testing.T) {
	h := newHarness(t, nil)
	h.engine.volumes[mysqlVolume] = databaseVolumeLabels()
	h.engine.volumes["excalibase-vol-app-disk-app-01"] = map[string]string{labelManaged: "true", labelProject: testProject, labelApp: "app-01"}
	if err := h.rt.TeardownProject(context.Background(), testProject, testDB); err != nil {
		t.Fatalf("teardown: %v", err)
	}
	if _, kept := h.engine.volumes[mysqlVolume]; !kept {
		t.Fatal("the teardown removed the database's data volume")
	}
	if _, gone := h.engine.volumes["excalibase-vol-app-disk-app-01"]; gone {
		t.Fatal("the teardown left an app disk behind")
	}
}

// The database's container still holds its volume while the apps are torn down: the engine refuses to remove it,
// which stopped the whole deletion before its backups were purged.
func TestTeardownProjectDoesNotFailOnAVolumeTheDatabaseHolds(t *testing.T) {
	h := newHarness(t, nil)
	h.engine.volumes[mysqlVolume] = databaseVolumeLabels()
	h.engine.containers["excalibase-proj-abc-mysql"] = &fakeContainer{
		id: "mysql-id", name: "excalibase-proj-abc-mysql", state: "running",
		config: container.Config{Labels: map[string]string{labelManaged: "true", labelProject: testProject}},
		host:   container.HostConfig{Mounts: []mount.Mount{{Type: mount.TypeVolume, Source: mysqlVolume, Target: "/var/lib/mysql"}}},
	}
	if err := h.rt.TeardownProject(context.Background(), testProject, testDB); err != nil {
		t.Fatalf("the teardown stopped on the database's own volume: %v", err)
	}
}

// The project filter takes a volume only when it names an app, even if the label is present and empty.
func TestRemoveVolumesKeepsAVolumeWithAnEmptyAppLabel(t *testing.T) {
	h := newHarness(t, nil)
	h.engine.volumes[mysqlVolume] = map[string]string{labelManaged: "true", labelProject: testProject, labelApp: ""}
	if err := h.rt.removeVolumes(context.Background(), labelProject, testProject); err != nil {
		t.Fatal(err)
	}
	if _, kept := h.engine.volumes[mysqlVolume]; !kept {
		t.Fatal("a volume with an empty app label was removed as an app disk")
	}
}
