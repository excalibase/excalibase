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

// Disk removal of one app takes only that app's disks, whatever else the project holds.
func TestDeleteAppWorkloadKeepsAVolumeWithoutTheAppLabel(t *testing.T) {
	h := newHarness(t, nil)
	h.engine.volumes[mysqlVolume] = map[string]string{labelManaged: "true", labelProject: testProject, labelApp: ""}
	if err := h.rt.removeVolumes(context.Background(), labelProject, testProject); err != nil {
		t.Fatal(err)
	}
	if _, kept := h.engine.volumes[mysqlVolume]; !kept {
		t.Fatal("a volume without an app label was removed as an app disk")
	}
}

// Every engine's data volume, as provisioning leaves it on a host: MySQL's named and labelled, Postgres's and
// DocumentDB's the image's anonymous volume (a 64-digit name, no labels). The teardown keeps each.
func TestTeardownProjectKeepsEveryEnginesDataVolume(t *testing.T) {
	anonymous := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	for engine, volumes := range map[string]map[string]map[string]string{
		"mysql":      {mysqlVolume: databaseVolumeLabels()},
		"postgres":   {anonymous: {}},
		"documentdb": {anonymous: {}},
	} {
		h := newHarness(t, nil)
		for name, labels := range volumes {
			h.engine.volumes[name] = labels
		}
		if err := h.rt.TeardownProject(context.Background(), testProject, testDB); err != nil {
			t.Fatalf("%s: teardown: %v", engine, err)
		}
		for name := range volumes {
			if _, kept := h.engine.volumes[name]; !kept {
				t.Errorf("%s: the teardown removed %s", engine, name)
			}
		}
	}
}
