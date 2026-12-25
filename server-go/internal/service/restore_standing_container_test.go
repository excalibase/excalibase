package service

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1228: a failed restore can leave the row naming a container it removed,
// with the one it built standing under the project's name. That one is copied.

type renamedDocker struct {
	*fakeDockerClientForAdapter
}

func (d *renamedDocker) ContainerState(_ context.Context, id string) (provisioner.ContainerState, error) {
	found := id == provisioner.DatabaseContainerName("dk-1") || id == "built"
	if !found {
		return provisioner.ContainerState{}, nil
	}
	return provisioner.ContainerState{ID: "built", Found: true, Running: true}, nil
}

func renamedFixture(t *testing.T) inPlaceFixture {
	t.Helper()
	f := newInPlaceFixture(t)
	f.adapter.SetDockerClient(&renamedDocker{f.dc})
	f.inst.Namespace = "removed"
	return f
}

func TestDockerReviveDatabasePointsTheRowAtTheStandingContainer(t *testing.T) {
	f := renamedFixture(t)
	if err := f.adapter.ReviveDatabase(context.Background(), f.inst); err != nil {
		t.Fatal(err)
	}
	row, _ := f.adapter.instances.FindByProjectID("dk-1")
	if f.inst.Namespace != "built" || row.Namespace != "built" {
		t.Fatalf("copy would be taken of %q (row %q)", f.inst.Namespace, row.Namespace)
	}
}

// A recreate of the container that stopped half way leaves the data in the one
// the row names, under another name: the database is not gone (EXC-1228).
func TestDockerDatabaseSetAsideUnderAnotherNameIsNotGone(t *testing.T) {
	f := newInPlaceFixture(t)
	f.adapter.SetDockerClient(&setAsideDocker{f.dc})
	f.inst.Namespace = "set-aside"

	id, found, err := f.adapter.DatabaseIdentity(context.Background(), f.inst)

	if err != nil || !found || id != "set-aside" {
		t.Fatalf("identity = %q %v %v", id, found, err)
	}
}

type setAsideDocker struct{ *fakeDockerClientForAdapter }

func (setAsideDocker) ContainerState(_ context.Context, id string) (provisioner.ContainerState, error) {
	if id != "set-aside" {
		return provisioner.ContainerState{}, nil
	}
	return provisioner.ContainerState{ID: "set-aside", Found: true}, nil
}
