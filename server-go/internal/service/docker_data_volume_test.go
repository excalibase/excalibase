package service

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// fakeVolumes is the named volumes of a fake engine, and what each database container mounted.
type fakeVolumes struct {
	owners  map[string]string
	mounted []provisioner.ContainerSpec
}

func (v *fakeVolumes) CreateDataVolume(_ context.Context, name, projectID string) error {
	if v.owners == nil {
		v.owners = map[string]string{}
	}
	v.owners[name] = projectID
	return nil
}

func (v *fakeVolumes) VolumeLabels(_ context.Context, name string) (map[string]string, error) {
	owner, ok := v.owners[name]
	if !ok {
		return nil, fmt.Errorf("volume %s: %w", name, provisioner.ErrVolumeNotFound)
	}
	return map[string]string{"excalibase.project": owner}, nil
}

func (v *fakeVolumes) RemoveVolume(_ context.Context, name string) error {
	delete(v.owners, name)
	return nil
}

func (v *fakeVolumes) note(spec provisioner.ContainerSpec) {
	if spec.DataVolumeName != "" {
		v.mounted = append(v.mounted, spec)
	}
}

func assertMounted(t *testing.T, v *fakeVolumes, volume, project string) {
	t.Helper()
	if len(v.mounted) == 0 {
		t.Fatalf("no database was created on a named volume")
	}
	last := v.mounted[len(v.mounted)-1]
	if last.DataVolumeName != volume || last.Project != project || last.DataVolume != provisioner.PostgresDataMount {
		t.Fatalf("mounted %q at %q for %q, want %q for %q", last.DataVolumeName, last.DataVolume, last.Project, volume, project)
	}
}

// EXC-1273: a restored copy keeps its data in a volume of its own project.
func TestARestoredCopyKeepsItsDataInItsOwnNamedVolume(t *testing.T) {
	f := newInPlaceFixture(t)
	f.adapter.SetProjectRegistrar(&fakeRegistrar{store: f.adapter.instances})
	if _, err := f.adapter.Restore(context.Background(), f.inst, domain.RestoreRequest{NewProjectName: "copy", TargetProjectID: "copy"}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	assertMounted(t, &f.dc.fakeVolumes, provisioner.DataVolumeNames("copy")[0], "copy")
}

// A volume left by a container removed by hand holds the only copy of what it had: an in-place restore
// must neither mount nor remove it.
func TestInPlaceRestoreLeavesALeftoverVolumeAlone(t *testing.T) {
	f := newInPlaceFixture(t)
	ctx := context.Background()
	names := provisioner.DataVolumeNames("dk-1")
	_ = f.dc.CreateDataVolume(ctx, names[0], "dk-1")
	point := time.Now().Add(-time.Hour)
	target, err := f.adapter.InPlaceRecoveryTarget(ctx, f.inst, domain.RestoreRequest{TargetTime: &domain.ZonedTime{Time: point}})
	if err != nil {
		t.Fatalf("target: %v", err)
	}
	if err := f.adapter.ReplaceDatabase(ctx, f.inst, target); err != nil {
		t.Fatalf("replace: %v", err)
	}
	assertMounted(t, &f.dc.fakeVolumes, names[1], "dk-1")
	if _, kept := f.dc.owners[names[0]]; !kept {
		t.Fatal("the leftover volume was removed")
	}
}

// The old database is kept until the new one serves, so the new one gets the other volume.
func TestAMajorUpgradeLoadsIntoTheOtherVolume(t *testing.T) {
	w := newDockerUpgradeWorld(t)
	names := provisioner.DataVolumeNames("dk-1")
	_ = w.engine.CreateDataVolume(context.Background(), names[0], "dk-1")
	if outcome := w.upgrader.Convert(context.Background(), w.inst, w.run(), w.progress); !outcome.Converted {
		t.Fatalf("outcome = %+v (calls %v)", outcome, w.engine.calls)
	}
	assertMounted(t, &w.engine.fakeVolumes, names[1], "dk-1")
}

func TestAMajorUpgradeWithNoFreeVolumeChangesNothing(t *testing.T) {
	w := newDockerUpgradeWorld(t)
	for _, name := range provisioner.DataVolumeNames("dk-1") {
		_ = w.engine.CreateDataVolume(context.Background(), name, "dk-1")
	}
	outcome := w.upgrader.Convert(context.Background(), w.inst, w.run(), w.progress)
	if outcome.Converted || !slices.Contains([]string{noFreeDataVolumePublic}, outcome.Public) {
		t.Fatalf("outcome = %+v", outcome)
	}
	if w.called("stop") || w.called("rename") {
		t.Fatalf("the old database was touched: %v", w.engine.calls)
	}
	w.assertPutBack(t)
}

func (v *fakeVolumes) RemoveContainerKeepingData(context.Context, string) error { return nil }

func (f *fakeDockerClientForAdapter) CreateContainerSpec(ctx context.Context, spec provisioner.ContainerSpec) (string, error) {
	f.note(spec)
	return f.CreateContainer(ctx, spec.Name, spec.Image, spec.Env, spec.Ports, spec.Limits)
}
