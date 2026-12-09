package main

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/dbid"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/iam/decision"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// accountDirectory says which org owns what, read from the database for the decision on a service account's
// request. While project containers are off no project resolves, as at the project gate.
type accountDirectory struct {
	flags features.Flags
	orgs  interface {
		FindOrgByID(ctx context.Context, id string) (*domain.Org, error)
	}
	projects interface {
		storage.ContainerFinder
		ProjectForDatabase(ctx context.Context, databaseID string) (*domain.Project, error)
	}
	aliases dbid.Lookup
}

func (d accountDirectory) FindOrgByID(ctx context.Context, id string) (*domain.Org, error) {
	return d.orgs.FindOrgByID(ctx, id)
}

func (d accountDirectory) FindProject(ctx context.Context, id string) (*domain.Project, error) {
	if !features.Enabled(ctx, d.flags, features.ProjectContainers) {
		return nil, storage.ErrContainerNotFound
	}
	return d.projects.FindProject(ctx, id)
}

func (d accountDirectory) ProjectForDatabase(ctx context.Context, databaseID string) (*domain.Project, error) {
	if !features.Enabled(ctx, d.flags, features.ProjectContainers) {
		return nil, storage.ErrContainerNotFound
	}
	return d.projects.ProjectForDatabase(ctx, databaseID)
}

func (d accountDirectory) DatabaseKey(ctx context.Context, alias string) (string, bool, error) {
	return d.aliases.DatabaseKey(ctx, alias)
}

// serviceAccountDecider is the one place a service account's request is judged. A store that cannot read
// accounts' policies, projects or database ids gives no decider, and the gate then refuses every account.
func serviceAccountDecider(store routerStores, d *handlerDeps) custommw.AccountDecider {
	grants, hasGrants := store.(iam.ServiceAccountGrantSource)
	projects, hasProjects := d.containerFinder.(interface {
		storage.ContainerFinder
		ProjectForDatabase(ctx context.Context, databaseID string) (*domain.Project, error)
	})
	aliases, hasAliases := store.(dbid.Lookup)
	if !hasGrants || !hasProjects || !hasAliases {
		return nil
	}
	return &decision.AccountDecider{
		Directory: accountDirectory{flags: d.features, orgs: store, projects: projects, aliases: aliases},
		Grants:    grants,
		Cache:     iam.NewCache(0),
	}
}
