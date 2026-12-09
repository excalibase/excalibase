package handler

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// projectSpellings reads the container a project id names, whichever way it is spelled.
type projectSpellings interface {
	FindProject(ctx context.Context, id string) (*domain.Project, error)
	ProjectForDatabase(ctx context.Context, databaseID string) (*domain.Project, error)
}

// tokenReachesProject is whether a token's binding allows the project in the
// path. Two spellings of one project are the same project, which the instance
// store can say when it also reads project containers (the Postgres store does);
// a binding that cannot be proved to name it is refused.
func (h *OrgHandler) tokenReachesProject(ctx context.Context, token *domain.AccessToken, pathProjectID string) bool {
	if auth.TokenBoundToProject(token, pathProjectID) {
		return true
	}
	bound, boundFound := h.containerOf(ctx, token.ProjectID)
	named, namedFound := h.containerOf(ctx, pathProjectID)
	return boundFound && namedFound && bound == named
}

func (h *OrgHandler) containerOf(ctx context.Context, projectID string) (containerID string, found bool) {
	containers, ok := h.instanceStore.(projectSpellings)
	if !ok {
		return "", false
	}
	read := containers.ProjectForDatabase
	if domain.IsContainerID(projectID) {
		read = containers.FindProject
	}
	container, err := read(ctx, projectID)
	if err != nil || container == nil {
		return "", false
	}
	return container.ID, true
}
