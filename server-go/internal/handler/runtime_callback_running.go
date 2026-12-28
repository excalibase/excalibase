package handler

import (
	"context"
	"fmt"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// requireProjectRunning is the check a runtime callback makes once its token
// is accepted. A runtime pod can outlive its project's right to run (owner
// suspended, project being deleted or restored), and its token still opens the
// callbacks: without this, such a pod keeps scheduling work and minting
// storage links. It asks what InternalInvoke asks (runtimeClientFor →
// CheckRunning, then the project row) and answers as invoke does, so the
// callbacks and invoke cannot drift apart. It reports whether the call may go on.
func requireProjectRunning(w http.ResponseWriter, ctx context.Context, guard *orgguard.Guard, instances storage.InstanceStore, projectID, action string) bool {
	running, err := guard.CheckRunning(ctx, projectID)
	if err == nil && !running {
		_, err = servableInstance(instances, projectID)
		if err == nil {
			// Gone between the two reads: it is not there to run.
			err = fmt.Errorf("%w: %s", ErrProjectDeleting, projectID)
		}
	}
	if err != nil {
		writeRuntimeUnavailable(w, action, err)
		return false
	}
	return true
}

// servableInstance reads the project's row and refuses one a teardown or a
// restore owns.
func servableInstance(instances storage.InstanceStore, projectID string) (*domain.DatabaseInstance, error) {
	if instances == nil {
		return nil, fmt.Errorf("no instance store configured")
	}
	inst, err := readProject(instances, projectID)
	if err != nil {
		return nil, fmt.Errorf("%w: read project: %w", errLookupFailed, err)
	}
	if inst == nil {
		return nil, fmt.Errorf("unknown project %s", projectID)
	}
	if domain.IsNotServable(inst.Status) {
		return nil, fmt.Errorf("%w: %s", notServableErr(inst.Status), projectID)
	}
	return inst, nil
}

// readProject reads the row within callLookupTimeout.
func readProject(instances storage.InstanceStore, projectID string) (*domain.DatabaseInstance, error) {
	return storage.Within(context.Background(), callLookupTimeout, func(ctx context.Context) (*domain.DatabaseInstance, error) {
		bounded, ok := instances.(interface {
			FindByProjectIDContext(ctx context.Context, projectID string) (*domain.DatabaseInstance, error)
		})
		if !ok {
			return instances.FindByProjectID(projectID)
		}
		return bounded.FindByProjectIDContext(ctx, projectID)
	})
}
