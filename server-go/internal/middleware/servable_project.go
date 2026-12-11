package middleware

import (
	"errors"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

// RequireServableProject refuses a request whose {projectId} names a project
// the platform must not serve — under teardown, or restored but not yet
// confirmed (domain.IsNotServable).
//
// It exists for the routes that carry a project id but sit outside
// RequireProjectAccess because they are anonymous: the public storage object
// path is the one that matters today. The answer is 404 rather than 409 —
// an anonymous caller is downloading a file, and a project it may not reach
// is indistinguishable from one that does not exist. A project that could not
// be read answers a retryable 503.
func RequireServableProject(instances storage.InstanceStore, owners ...*orgguard.Guard) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// No store wired means no opinion: a deployment that never
			// passed one must not lose the route entirely.
			if instances == nil {
				next.ServeHTTP(w, r)
				return
			}
			projectID := chi.URLParam(r, projectIDParam)
			if projectID == "" {
				next.ServeHTTP(w, r)
				return
			}
			if refuseUnservable(w, r, instances, projectID) || refuseSuspendedServing(w, r, projectID, owners) {
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// refuseUnservable answers for a project that is absent or not servable (404),
// or that could not be read (retryable 503).
func refuseUnservable(w http.ResponseWriter, r *http.Request, instances storage.InstanceStore, projectID string) bool {
	inst, err := findProject(r.Context(), instances, projectID)
	if err != nil {
		refuseUnread(w)
		return true
	}
	if inst == nil || domain.IsNotServable(inst.Status) {
		http.Error(w, errBodyProjectNotFound, http.StatusNotFound)
		return true
	}
	return false
}

// refuseSuspendedServing answers for a project whose owner is suspended, so its
// public files and end-user storage stop being served (EXC-845): 404 like an
// absent project, or a retryable 503 when the standing could not be read.
func refuseSuspendedServing(w http.ResponseWriter, r *http.Request, projectID string, owners []*orgguard.Guard) bool {
	for _, guard := range owners {
		err := guard.CheckServing(r.Context(), projectID)
		switch {
		case err == nil:
		case errors.Is(err, orgguard.ErrOrgSuspended):
			http.Error(w, errBodyProjectNotFound, http.StatusNotFound)
			return true
		default:
			refuseUnread(w)
			return true
		}
	}
	return false
}

// refuseUnread answers for a project that could not be read: never the 404 that
// says it is gone, which a browser or CDN may keep.
func refuseUnread(w http.ResponseWriter) {
	w.Header().Set(headerRetryAfter, "5")
	writeSuspendedBody(w, http.StatusServiceUnavailable, errBodyUnavailable)
}
