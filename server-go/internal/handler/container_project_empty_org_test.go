package handler

import (
	"context"
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type countedServices struct {
	storage.ProjectWriteStore
	asked int
}

func (c *countedServices) ServicesOfOrg(ctx context.Context, orgID string) (map[string][]domain.ProjectService, error) {
	c.asked++
	return c.ProjectWriteStore.ServicesOfOrg(ctx, orgID)
}

// EXC-1412: an org with no project has no services to read.
func TestAnOrgWithoutAProjectHasNoServicesRead(t *testing.T) {
	f := newContainerFixture(t, domain.OrgRoleOwner, 0)
	counted := &countedServices{ProjectWriteStore: f.projects}
	f.handler.projects = counted
	if w := f.do(http.MethodGet, "/api/projects", ""); w.Code != http.StatusOK || w.Body.String() != "[]\n" || counted.asked != 0 {
		t.Fatalf("%d %q, services read %d times", w.Code, w.Body, counted.asked)
	}
	f.create(t)
	if w := f.do(http.MethodGet, "/api/projects", ""); w.Code != http.StatusOK || counted.asked != 1 {
		t.Fatalf("%d, services read %d times", w.Code, counted.asked)
	}
}
