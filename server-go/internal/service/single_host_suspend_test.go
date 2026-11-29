package service

import (
	"context"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// On Kubernetes a suspension withdraws the public database Service. On a single
// host the port is bound by the container itself, so the container stops, and
// an unsuspend starts it again (EXC-845).

func TestSuspendingASingleHostProjectStopsItsDatabaseContainer(t *testing.T) {
	endpoints := singleHostEndpoints(t, false, map[string]provisioner.ContainerState{
		singleHostContainer: runningWithPorts(map[string]int{"5432": 32801}),
	})
	docker := endpoints.docker.(*gatewayStates).recordingDocker
	inst, _ := endpoints.instances.FindByProjectID("proj-docsvc001")

	if err := endpoints.Withdraw(context.Background(), inst); err != nil {
		t.Fatalf("Withdraw: %v", err)
	}
	if !slices.Contains(docker.calls, "stop:"+singleHostContainer) {
		t.Fatalf("the database container keeps its published port: %v", docker.calls)
	}
}

func TestSuspendingASingleHostDocumentDBProjectStopsItsGatewayToo(t *testing.T) {
	gateway := provisioner.DocumentDBGatewayName("proj-docsvc001")
	endpoints := singleHostEndpoints(t, true, map[string]provisioner.ContainerState{
		singleHostContainer: runningWithPorts(map[string]int{"5432": 32801, "10260": 32802}),
		gateway:             {Found: true, Running: true},
	})
	docker := endpoints.docker.(*gatewayStates).recordingDocker
	inst, _ := endpoints.instances.FindByProjectID("proj-docsvc001")

	if err := endpoints.Withdraw(context.Background(), inst); err != nil {
		t.Fatalf("Withdraw: %v", err)
	}
	if !slices.Contains(docker.calls, "stop:"+gateway) || !slices.Contains(docker.calls, "stop:"+singleHostContainer) {
		t.Fatalf("the Mongo port must close with the database: %v", docker.calls)
	}
}

func TestSuspendingAContainerThatIsAlreadyStoppedOrGoneDoesNothing(t *testing.T) {
	endpoints := singleHostEndpoints(t, false, map[string]provisioner.ContainerState{
		singleHostContainer: {Found: true, Running: false},
	})
	docker := endpoints.docker.(*gatewayStates).recordingDocker
	inst, _ := endpoints.instances.FindByProjectID("proj-docsvc001")

	if err := endpoints.Withdraw(context.Background(), inst); err != nil {
		t.Fatalf("Withdraw: %v", err)
	}
	if len(docker.calls) != 0 {
		t.Fatalf("a stopped container needs no stop: %v", docker.calls)
	}
}

func TestUnsuspendingASingleHostProjectStartsItsDatabaseContainerAgain(t *testing.T) {
	endpoints := singleHostEndpoints(t, false, map[string]provisioner.ContainerState{
		singleHostContainer: {Found: true, Running: false},
	})
	docker := endpoints.docker.(*gatewayStates).recordingDocker
	inst, _ := endpoints.instances.FindByProjectID("proj-docsvc001")

	if err := endpoints.Publish(context.Background(), inst); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if !slices.Contains(docker.calls, "start:"+singleHostContainer) {
		t.Fatalf("the database did not come back: %v", docker.calls)
	}
}

func TestUnsuspendingADocumentDBProjectRestartsTheGatewayInTheNewNamespace(t *testing.T) {
	gateway := provisioner.DocumentDBGatewayName("proj-docsvc001")
	endpoints := singleHostEndpoints(t, true, map[string]provisioner.ContainerState{
		singleHostContainer: {Found: true, Running: false},
		gateway:             {Found: true, Running: false},
	})
	docker := endpoints.docker.(*gatewayStates).recordingDocker
	inst, _ := endpoints.instances.FindByProjectID("proj-docsvc001")

	if err := endpoints.Publish(context.Background(), inst); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if docker.index("start:"+singleHostContainer) < 0 || docker.index("start:"+gateway) < docker.index("start:"+singleHostContainer) {
		t.Fatalf("the gateway must start after the database it shares a namespace with: %v", docker.calls)
	}
}

func TestReleaseOnASingleHostLeavesTheContainersToTheirOwnTeardown(t *testing.T) {
	endpoints := singleHostEndpoints(t, false, nil)
	docker := endpoints.docker.(*gatewayStates).recordingDocker
	inst, _ := endpoints.instances.FindByProjectID("proj-docsvc001")
	if err := endpoints.Release(context.Background(), inst); err != nil || len(docker.calls) != 0 {
		t.Fatalf("Release: %v, calls %v", err, docker.calls)
	}
}

var _ PublicEndpointReconciler = (*SingleHostEndpointService)(nil)
