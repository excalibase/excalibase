package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1228: a failed restore can leave the row naming a container it removed,
// with the one it built standing under the project's name. That one is asked,
// and copied.

type renamedDocker struct {
	*fakeDockerClientForAdapter
	stateErr error
	running  bool
}

func (d *renamedDocker) ContainerState(_ context.Context, id string) (provisioner.ContainerState, error) {
	if d.stateErr != nil {
		return provisioner.ContainerState{}, d.stateErr
	}
	found := id == provisioner.DatabaseContainerName("dk-1") || id == "built"
	if !found {
		return provisioner.ContainerState{}, nil
	}
	return provisioner.ContainerState{ID: "built", Found: true, Running: d.running}, nil
}

func (d *renamedDocker) ExecInContainerStdin(_ context.Context, id string, _ []string, _ string) (string, error) {
	if id != "built" {
		return "", errors.New("no such container")
	}
	return "1\n", nil
}

func renamedFixture(t *testing.T) (inPlaceFixture, *renamedDocker) {
	t.Helper()
	f := newInPlaceFixture(t)
	docker := &renamedDocker{fakeDockerClientForAdapter: f.dc, running: true}
	f.adapter.SetDockerClient(docker)
	f.inst.Namespace = "removed"
	return f, docker
}

func TestDockerDatabaseAnswersByTheProjectsName(t *testing.T) {
	f, docker := renamedFixture(t)
	ctx := context.Background()
	if !f.adapter.DatabaseAnswers(ctx, f.inst) {
		t.Error("the database standing under the project's name answers")
	}
	docker.running = false
	if f.adapter.DatabaseAnswers(ctx, f.inst) {
		t.Error("a stopped container answers nothing")
	}
	docker.stateErr = errors.New("engine is busy")
	if !f.adapter.DatabaseAnswers(ctx, f.inst) {
		t.Error("an engine that cannot be asked proves no silence")
	}
}

func TestDockerReviveDatabasePointsTheRowAtTheStandingContainer(t *testing.T) {
	f, _ := renamedFixture(t)
	if err := f.adapter.ReviveDatabase(context.Background(), f.inst); err != nil {
		t.Fatal(err)
	}
	row, _ := f.adapter.instances.FindByProjectID("dk-1")
	if f.inst.Namespace != "built" || row.Namespace != "built" {
		t.Fatalf("copy would be taken of %q (row %q)", f.inst.Namespace, row.Namespace)
	}
}

