package middleware

import (
	"github.com/excalibase/provisioning-poc/internal/overbreak"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

// gateAccountAccess binds the path project to a service account's permit. The permit was given by the decision
// that read the project from the database; this gate resolves the same path again and accepts it only when it
// is the same project of the same org. It reads no membership and no role: there is none to read.
func gateAccountAccess(w http.ResponseWriter, r *http.Request, instStore storage.InstanceStore, containers storage.ContainerFinder) (*ProjectAccess, bool) {
	ctx := r.Context()
	permit, permitted := auth.ServiceAccountPermitOf(ctx)
	if !permitted {
		http.Error(w, errBodyUnauthenticated, http.StatusUnauthorized)
		return nil, false
	}
	projectID := chi.URLParam(r, projectIDParam)
	access := ProjectAccessFromContext(ctx)
	if access == nil {
		var err error
		access, err = lookupAccessTarget(ctx, projectID, instStore, containers)
		if err != nil {
			writeProjectUnavailable(w)
			return nil, false
		}
	}
	if access == nil || !access.Account && !coversPermit(access, permit) {
		http.Error(w, errBodyProjectNotFound, http.StatusNotFound)
		return nil, false
	}
	access.Account = true
	return access, true
}

// coversPermit is whether the resolved project is the one the permit was given for.
func coversPermit(access *ProjectAccess, permit auth.ServiceAccountPermit) bool {
	return permit.TargetID != "" && access.orgID() == permit.OrgID && access.targetID() == permit.TargetID
}

// targetID is the id the decision names a project by: a container's prj- id, or a database's internal key.
func (a *ProjectAccess) targetID() string {
	if a.Container != nil {
		return a.Container.ID
	}
	return a.Instance.ProjectID
}

func writeProjectUnavailable(w http.ResponseWriter) {
	overbreak.NothingRan(w)
	w.Header().Set(headerRetryAfter, "5")
	w.Header().Set(headerContentType, jsonContentType)
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write([]byte(errBodyUnavailable))
}
