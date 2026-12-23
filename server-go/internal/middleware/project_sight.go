package middleware

import (
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// sightWriter lets an answer ask what its reader may do with a project, for a refusal that would name one.
type sightWriter struct {
	http.ResponseWriter
	rights rightsOnProject
}

// rightsOnProject says whether the reader may see a project named, and delete it.
type rightsOnProject = func(projectID string, databaseless bool) (see, remove bool)

// Unwrap keeps http.ResponseController reaching the server's writer.
func (w *sightWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Flush keeps a streamed answer streaming.
func (w *sightWriter) Flush() { _ = http.NewResponseController(w.ResponseWriter).Flush() }

// ProjectSight hands writes the answer to "may this caller see that project". Reads are left alone:
// only a step that changes something is refused for want of room, and streams and upgrades stay untouched.
func ProjectSight(instances storage.InstanceStore, orgs storage.OrgStore) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
				next.ServeHTTP(w, r)
				return
			}
			rights := func(projectID string, databaseless bool) (bool, bool) {
				ctx := r.Context()
				access := ResolveProjectAccess(ctx, auth.GetUser(ctx), auth.GetToken(ctx), projectID, instances, orgs)
				// The name is the database's, where there is one, so seeing the project alone does not show it.
				see := access.May(authz.ProjectGet) && (databaseless || access.May(authz.DatabaseGet))
				// What DELETE /api/provision/{id}, the way to delete a waiting project now, asks.
				return see, access.May(authz.DatabaseDelete)
			}
			next.ServeHTTP(&sightWriter{ResponseWriter: w, rights: rights}, r)
		})
	}
}

// MaySee is the sight w carries; nil, which sees nothing, when it carries none.
func MaySee(w http.ResponseWriter) rightsOnProject {
	for w != nil {
		if seeing, ok := w.(*sightWriter); ok {
			return seeing.rights
		}
		unwrapper, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return nil
		}
		w = unwrapper.Unwrap()
	}
	return nil
}
