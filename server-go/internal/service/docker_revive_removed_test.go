package service

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// removedDocker is an engine whose database container was removed by hand: it has one again once it
// is created.
type removedDocker struct {
	*fakeDockerClientForAdapter
}

func (d *removedDocker) made(id string) bool {
	return d.createdName != "" && (id == d.createdName || id == d.createdContainerID())
}

func (d *removedDocker) ContainerStatus(_ context.Context, id string) (string, error) {
	if d.made(id) {
		return "running", nil
	}
	return "not_found", nil
}

func (d *removedDocker) ContainerState(_ context.Context, id string) (provisioner.ContainerState, error) {
	if !d.made(id) {
		return provisioner.ContainerState{}, nil
	}
	return provisioner.ContainerState{ID: d.createdContainerID(), Found: true, Running: true}, nil
}

// EXC-1273: an in-place restore sets a removed database up again first, so it is copied before it is
// replaced and its volume does not stay behind to block a later major upgrade.
func TestReviveSetsARemovedDatabaseUpAgainOverItsVolume(t *testing.T) {
	f := newInPlaceFixture(t)
	ctx := context.Background()
	f.adapter.SetDockerClient(&removedDocker{f.dc})
	f.adapter.SetRestorePlanSource(dockerPlan{})
	f.inst.Namespace = "removed"
	f.inst.PostgresVersion = "17"
	volume := provisioner.DataVolumeNames("dk-1")[0]
	_ = f.dc.CreateDataVolume(ctx, volume, "dk-1")

	if err := f.adapter.ReviveDatabase(ctx, f.inst); err != nil {
		t.Fatal(err)
	}

	assertMounted(t, &f.dc.fakeVolumes, volume, "dk-1")
	id, found, err := f.adapter.DatabaseIdentity(ctx, f.inst)
	row, _ := f.adapter.instances.FindByProjectID("dk-1")
	if err != nil || !found || row.Namespace != id || id != f.dc.createdContainerID() {
		t.Fatalf("identity %q %v %v, row %q", id, found, err, row.Namespace)
	}
}

type dockerPlan struct{}

func (dockerPlan) RestorePlan(context.Context, *domain.DatabaseInstance) (RestorePlan, error) {
	return RestorePlan{Config: config.TierConfig{Memory: "512Mi", CPU: "0.5"}}, nil
}
