package apppreviews

import (
	"context"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// ProjectStanding reads whether a project may run previews: its account must not be suspended, and the project
// must be one the platform serves (not in its deletion grace, being deleted or restored). Every read is fresh.
type ProjectStanding struct {
	guard      *orgguard.Guard
	instances  storage.InstanceStore
	containers storage.ContainerFinder
}

var _ Standing = ProjectStanding{}

func NewProjectStanding(guard *orgguard.Guard, instances storage.InstanceStore, containers storage.ContainerFinder) ProjectStanding {
	return ProjectStanding{guard: guard, instances: instances, containers: containers}
}

// Serving answers false for a project that is suspended or going away, and an error for one it cannot read.
func (p ProjectStanding) Serving(ctx context.Context, projectID string) (bool, error) {
	// CheckProject reads the suspension lists afresh and refuses a suspended org owner and a suspended creator alike.
	if err := p.guard.CheckProject(ctx, projectID); errors.Is(err, orgguard.ErrOrgSuspended) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	status, err := p.status(ctx, projectID)
	if err != nil {
		return false, err
	}
	return !domain.IsNotServable(status) && status != string(domain.ProjectDeleted), nil
}

// status is the project's lifecycle status, or "" for a project that is not known: the app lookup says so itself.
func (p ProjectStanding) status(ctx context.Context, projectID string) (string, error) {
	if domain.IsContainerID(projectID) {
		if p.containers == nil {
			return "", errors.New("no container store to read the project from")
		}
		container, err := p.containers.FindProject(ctx, projectID)
		if errors.Is(err, storage.ErrContainerNotFound) {
			return "", nil
		}
		if err != nil {
			return "", fmt.Errorf("read the project: %w", err)
		}
		return string(container.Status), nil
	}
	inst, err := p.instances.FindByProjectID(projectID)
	if err != nil {
		return "", fmt.Errorf("read the project: %w", err)
	}
	if inst == nil {
		return "", nil
	}
	return inst.Status, nil
}
