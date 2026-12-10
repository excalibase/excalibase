package main

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// stoppedProjectSweepInterval is how long a pod may keep connections to a
// project another pod paused or is deleting.
const stoppedProjectSweepInterval = 10 * time.Second

// stoppedProjectReadTimeout bounds one project's status read.
var stoppedProjectReadTimeout = 3 * time.Second

// connectionHolder is what keeps connections to project databases.
type connectionHolder interface {
	HeldProjects() []string
	ProjectStatusChanged(projectID, status string)
}

// startStoppedProjectSweep tells this pod's connection holders about projects
// another pod stopped: the lifecycle hooks run only on the pod that did the work
// (EXC-916). One replica has no other pod and runs nothing.
func startStoppedProjectSweep(cfg config.AppConfig, instances storage.InstanceStore, holders ...connectionHolder) func() {
	if cfg.ProvisioningReplicas < 2 {
		return func() {
			// one replica: its own hooks see every change.
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		ticker := time.NewTicker(stoppedProjectSweepInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				dropStoppedProjects(ctx, instances, holders)
			}
		}
	}()
	return cancel
}

// dropStoppedProjects passes each held project's current status to its holder,
// which closes what it holds for one that is paused or going away. A project
// whose status cannot be read keeps its connections until the next sweep, and
// never holds up the projects after it.
func dropStoppedProjects(ctx context.Context, instances storage.InstanceStore, holders []connectionHolder) {
	for _, holder := range holders {
		for _, projectID := range holder.HeldProjects() {
			inst, err := readProjectStatus(ctx, instances, projectID)
			if err != nil {
				log.Printf("WARN: stopped-project sweep: read %s: %v", projectID, err)
				continue
			}
			status := string(domain.StatusDeleting)
			if inst != nil {
				status = inst.Status
			}
			holder.ProjectStatusChanged(projectID, status)
		}
	}
}

// readProjectStatus reads the project's row, bounded so a connection that stops
// answering cannot stall the sweep.
func readProjectStatus(ctx context.Context, instances storage.InstanceStore, projectID string) (*domain.DatabaseInstance, error) {
	finder, ok := instances.(interface {
		FindByProjectIDContext(ctx context.Context, projectID string) (*domain.DatabaseInstance, error)
	})
	if !ok {
		return instances.FindByProjectID(projectID)
	}
	readCtx, cancel := context.WithTimeout(ctx, stoppedProjectReadTimeout)
	defer cancel()
	return finder.FindByProjectIDContext(readCtx, projectID)
}
