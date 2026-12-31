package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// The pass repeats a restore on an account that is open already: nothing that serves may be interrupted.
func TestPublishingARunningSingleHostDatabaseInterruptsNothing(t *testing.T) {
	started := time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)
	for name, documents := range map[string]bool{"postgres": false, "documentdb": true} {
		t.Run(name, func(t *testing.T) {
			database := runningWithPorts(map[string]int{"5432": 32801})
			database.StartedAt = started
			states := map[string]provisioner.ContainerState{singleHostContainer: database}
			if documents {
				states[provisioner.DocumentDBGatewayName("proj-docsvc001")] = provisioner.ContainerState{Found: true, Running: true, StartedAt: started.Add(time.Second)}
			}
			endpoints := singleHostEndpoints(t, documents, states)
			docker := endpoints.docker.(*gatewayStates).recordingDocker
			inst, _ := endpoints.instances.FindByProjectID("proj-docsvc001")
			if err := endpoints.Publish(context.Background(), inst); err != nil {
				t.Fatal(err)
			}
			if len(docker.calls) != 0 {
				t.Errorf("a running %s project is touched on every pass: %v", name, docker.calls)
			}
		})
	}
}

func TestPublishingSaysWhenTheGatewayCannotBeRead(t *testing.T) {
	endpoints := singleHostEndpoints(t, true, map[string]provisioner.ContainerState{singleHostContainer: runningWithPorts(map[string]int{"5432": 32801})})
	states := endpoints.docker.(*gatewayStates)
	endpoints.docker = &unreadableGateway{states}
	inst, _ := endpoints.instances.FindByProjectID("proj-docsvc001")
	if err := endpoints.Publish(context.Background(), inst); !errors.Is(err, errGatewayUnreadable) {
		t.Errorf("err = %v", err)
	}
}

// A server that died between starting the database and restarting its gateway leaves the gateway stopped or older
// than the database: the next pass has to restart it.
func TestAGatewayLeftBehindByADeadServerIsRestarted(t *testing.T) {
	at := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	gateway := provisioner.DocumentDBGatewayName("proj-docsvc001")
	for name, left := range map[string]provisioner.ContainerState{
		"older than the database": {Found: true, Running: true, StartedAt: at.Add(-time.Hour)},
		"stopped":                 {Found: true, StartedAt: at.Add(-time.Hour)},
	} {
		t.Run(name, func(t *testing.T) {
			database := runningWithPorts(map[string]int{"5432": 32801})
			database.StartedAt = at
			endpoints := singleHostEndpoints(t, true, map[string]provisioner.ContainerState{singleHostContainer: database, gateway: left})
			docker := endpoints.docker.(*gatewayStates).recordingDocker
			inst, _ := endpoints.instances.FindByProjectID("proj-docsvc001")
			err := endpoints.Publish(context.Background(), inst)
			t.Logf("calls %v, err %v", docker.calls, err)
			if len(docker.calls) == 0 {
				t.Error("the gateway stays unusable")
			}
		})
	}
}

var errGatewayUnreadable = errors.New("the engine does not answer")

type unreadableGateway struct{ *gatewayStates }

func (u *unreadableGateway) ContainerState(ctx context.Context, id string) (provisioner.ContainerState, error) {
	if id != singleHostContainer {
		return provisioner.ContainerState{}, errGatewayUnreadable
	}
	return u.gatewayStates.ContainerState(ctx, id)
}
