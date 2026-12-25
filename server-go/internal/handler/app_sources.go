package handler

import (
	"context"
	"errors"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type projectSources struct {
	instances storage.InstanceStore
	plans     ProjectPlans
	// databases finds the other databases of the project's container; nil is the project's own only.
	databases *service.AppDatabases
}

// ProjectPlans answers which plan a project's organisation is on now.
type ProjectPlans interface {
	ProjectPlanTier(ctx context.Context, projectID string) (domain.TierType, error)
}

// NewProjectSourceLookup answers both questions an app write asks about the
// project it is being written to: which plan sizes it, and whether it exposes
// the source a reference names.
func NewProjectSourceLookup(instances storage.InstanceStore, plans ProjectPlans) apphost.ProjectFacts {
	return projectSources{instances: instances, plans: plans}
}

// NewContainerSourceLookup is NewProjectSourceLookup where a reference may also name another database of
// the project's container, as databases allows (EXC-946).
func NewContainerSourceLookup(instances storage.InstanceStore, plans ProjectPlans, databases *service.AppDatabases) apphost.ProjectFacts {
	return projectSources{instances: instances, plans: plans, databases: databases}
}

// Tier is the organisation's current plan: it sizes an app exactly as it
// sizes the project, and a caller never names one.
func (p projectSources) Tier(ctx context.Context, projectID string) (domain.TierType, error) {
	if p.plans == nil {
		return "", errors.New("no plan source")
	}
	return p.plans.ProjectPlanTier(ctx, projectID)
}

func (p projectSources) HasSource(projectID string, kind apphost.SourceKind, name string) (bool, error) {
	if kind != apphost.SourceDatabase {
		return false, nil
	}
	inst, err := p.findDatabase(projectID, name)
	if err != nil {
		return false, err
	}
	// A database still being built is not a source yet: its address exists
	// only once provisioning has finished, so a reference to it now would be
	// a reference to nothing.
	if inst == nil || inst.DatabaseName == "" ||
		domain.IsNotServable(inst.Status) || domain.IsBuildingStatus(inst.Status) {
		return false, nil
	}
	return inst.DatabaseName == name || inst.ProjectID == name, nil
}

// findDatabase is the database a reference names: the project's own row, or with a container lookup the one
// of its container that carries the name. A name two databases share names none.
func (p projectSources) findDatabase(projectID, name string) (*domain.DatabaseInstance, error) {
	if p.databases == nil {
		return p.instances.FindByProjectID(projectID)
	}
	inst, err := p.databases.Find(context.Background(), projectID, name)
	if errors.Is(err, service.ErrDatabaseNameAmbiguous) {
		return nil, nil
	}
	return inst, err
}
