package handler

import (
	"context"
	"errors"
	"log"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// CreateBareProject makes a project with no database the way Studio's create does, with deletion
// protection off, so that the caller who made it can delete it through the same API. The delete waits
// as any other; a database added to the project turns protection on as for any new database.
func (h *ProvisioningHandler) CreateBareProject(ctx context.Context, orgID, ownerID, name string) (*domain.ProvisioningResponse, error) {
	resp, err := h.svc.Provision(ctx, domain.ProvisioningRequest{OrgID: orgID, OwnerID: ownerID, ProjectName: name, NoDatabase: true})
	if err != nil || resp.Status == string(domain.StageFailed) {
		return resp, err
	}
	// The project exists either way; a failure here leaves it protected, which the caller can turn off.
	if err := h.svc.SetDeletionProtection(resp.ProjectID, false); err != nil {
		log.Printf("ERROR: turn off deletion protection of the new project %s: %v", resp.ProjectID, err)
	}
	return resp, nil
}

// createAsStudioDoes answers POST /api/projects with the project Studio's create would have made, so that
// Studio finds it. It reports whether it answered; where no database-less project can be built (a single
// host) the caller makes the container alone.
func (h *ContainerProjectHandler) createAsStudioDoes(w http.ResponseWriter, r *http.Request, orgID, ownerID, name string) bool {
	if h.databases == nil {
		return false
	}
	resp, err := h.databases.CreateBareProject(r.Context(), orgID, ownerID, name)
	switch {
	case errors.Is(err, service.ErrNoDatabaseNeedsKubernetes):
		return false
	case err != nil:
		if !writeProjectCreationError(w, err) {
			log.Printf("ERROR: create project: %v", err)
			httpError(w, errContainerFailed, http.StatusInternalServerError)
		}
	case resp.Status == string(domain.StageFailed):
		httpError(w, errContainerFailed, http.StatusInternalServerError)
	default:
		h.writeContainerOf(w, r, orgID, resp.ProjectID)
	}
	return true
}

// writeContainerOf answers 201 with the container made for the row.
func (h *ContainerProjectHandler) writeContainerOf(w http.ResponseWriter, r *http.Request, orgID, rowID string) {
	projects, err := h.projects.ProjectsOfOrg(r.Context(), orgID)
	for i := range projects {
		if projects[i].LegacyID != rowID {
			continue
		}
		services, err := h.projects.ServicesOfProject(r.Context(), projects[i].ID)
		if err != nil {
			break
		}
		writeJSONStatus(w, http.StatusCreated, containerView(r.Context(), &projects[i], shownServices(services)))
		return
	}
	log.Printf("ERROR: read the project made for %s: %v", rowID, err)
	httpError(w, errContainerFailed, http.StatusInternalServerError)
}
