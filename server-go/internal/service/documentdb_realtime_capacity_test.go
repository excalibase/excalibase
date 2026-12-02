package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

var freeTier = config.TierConfig{Instances: 1, CPU: "0.5", Memory: "512Mi"}

// A cluster with room for exactly one plain project: 560m, 704Mi, three pods.
func exactlyOneProject() k8s.ClusterCapacity {
	return k8s.ClusterCapacity{
		AllocatableCPUMilli: 1560, RequestedCPUMilli: 1000,
		AllocatableMemBytes: 1704 * 1024 * 1024, RequestedMemBytes: 1000 * 1024 * 1024,
		AllocatablePods: 10, Pods: 7,
	}
}

func TestAPlainProjectFitsWhereItsFootprintIsFree(t *testing.T) {
	svc, _, mock := setupProvisioningTest(t)
	mock.Capacity = exactlyOneProject()
	if err := svc.checkClusterCapacity(freeTier, false); err != nil {
		t.Fatalf("refused: %v", err)
	}
}

// A DocumentDB project set up for realtime runs a document watcher too.
func TestADocumentWatcherIsCountedInTheCapacityCheck(t *testing.T) {
	for name, capacity := range map[string]func(k8s.ClusterCapacity) k8s.ClusterCapacity{
		"cpu": func(c k8s.ClusterCapacity) k8s.ClusterCapacity {
			c.AllocatableCPUMilli += 49
			c.AllocatableMemBytes += 128 * 1024 * 1024
			c.AllocatablePods++
			return c
		},
		"memory": func(c k8s.ClusterCapacity) k8s.ClusterCapacity {
			c.AllocatableCPUMilli += 50
			c.AllocatableMemBytes += 127 * 1024 * 1024
			c.AllocatablePods++
			return c
		},
		"pods": func(c k8s.ClusterCapacity) k8s.ClusterCapacity {
			c.AllocatableCPUMilli += 50
			c.AllocatableMemBytes += 128 * 1024 * 1024
			return c
		},
	} {
		t.Run(name, func(t *testing.T) {
			svc, _, mock := setupProvisioningTest(t)
			mock.Capacity = capacity(exactlyOneProject())
			err := svc.checkClusterCapacity(freeTier, true)
			if !errors.Is(err, errNotEnoughCapacity) && !errors.Is(err, ErrNoPodSlots) {
				t.Fatalf("err %v, want a refusal: the document watcher does not fit", err)
			}
		})
	}
}

func TestADocumentWatcherFitsWhereItsFootprintIsFree(t *testing.T) {
	svc, _, mock := setupProvisioningTest(t)
	capacity := exactlyOneProject()
	capacity.AllocatableCPUMilli += 50
	capacity.AllocatableMemBytes += 128 * 1024 * 1024
	capacity.AllocatablePods++
	mock.Capacity = capacity
	if err := svc.checkClusterCapacity(freeTier, true); err != nil {
		t.Fatalf("refused: %v", err)
	}
}

// An existing project's set-up adds a pod: a full cluster refuses it before anything changes.
func TestSettingUpAClusterWithNoRoomForTheWatcherIsRefused(t *testing.T) {
	h, inst, _ := clusterDocuments(t, documentDBAnswers{walLevel: "logical"})
	h.kube.Capacity = k8s.ClusterCapacity{
		AllocatableCPUMilli: 1000, RequestedCPUMilli: 960,
		AllocatableMemBytes: 1024 * 1024 * 1024, RequestedMemBytes: 512 * 1024 * 1024,
	}
	if _, err := h.svc.EnableDocumentDBRealtime(context.Background(), inst.ProjectID, false); !errors.Is(err, errNotEnoughCapacity) {
		t.Fatalf("err %v, want the capacity refusal", err)
	}
	if ranRealtimeSQL(h.kube.ExecCommands) || len(h.kube.HelmReleases) != 0 {
		t.Fatal("a refused set-up changed the project")
	}
}

// Creating a DocumentDB project with the feature on counts its document watcher's pod.
func TestProvisioningADocumentDBProjectCountsTheDocumentWatcher(t *testing.T) {
	for name, on := range map[string]bool{"feature on": true, "feature off": false} {
		t.Run(name, func(t *testing.T) {
			svc, _ := documentDBProvisionService(t)
			if on {
				svc.SetFeatures(features.NewStatic(features.DocumentDBRealtime))
			}
			// Pod room for the plan's database copies and the sidecars, nothing more.
			capacity := roomyNodes(5)
			capacity.AllocatablePods = 110
			capacity.Pods = capacity.AllocatablePods - int64(5+projectSidecarPods)
			svc.k8sClient.(*k8s.MockClient).Capacity = capacity
			_, err := svc.Provision(context.Background(), documentDBRequest("docs", true))
			if refused := errors.Is(err, ErrNoPodSlots); refused != on {
				t.Fatalf("err = %v, want refused=%t", err, on)
			}
		})
	}
}

// Running the set-up again on a full cluster is not refused: its watcher already has its room.
func TestSettingUpAgainOnAFullClusterIsNotRefused(t *testing.T) {
	h, inst, _ := clusterDocuments(t, documentDBAnswers{walLevel: "logical", setUp: true})
	h.kube.Capacity = k8s.ClusterCapacity{
		AllocatableCPUMilli: 1000, RequestedCPUMilli: 960,
		AllocatableMemBytes: 1024 * 1024 * 1024, RequestedMemBytes: 512 * 1024 * 1024,
	}
	if _, err := h.svc.EnableDocumentDBRealtime(context.Background(), inst.ProjectID, false); err != nil {
		t.Fatalf("a set-up project was refused on running the set-up again: %v", err)
	}
}
