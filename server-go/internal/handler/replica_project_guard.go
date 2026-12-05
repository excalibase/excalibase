package handler

import (
	"log"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

const errReplicaHoldsNoWorkloads = "a read replica holds no apps or sites; put them in a project with a primary database"

// RefuseWritesToReplica answers 409 to any change aimed at a read replica's project, for the subtrees that
// put apps and sites into a project: a replica refuses writes, so nothing may be deployed onto it (EXC-956).
// Reads pass. A project it cannot read is refused rather than let through.
func RefuseWritesToReplica(instances storage.ContainerInstanceFinder) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
				next.ServeHTTP(w, r)
				return
			}
			projectID := chi.URLParam(r, projectParam)
			inst, err := instances.FindByProjectID(projectID)
			if err != nil {
				log.Printf("ERROR: read the project %s to place a workload: %v", projectID, err)
				httpError(w, "the project could not be read", http.StatusInternalServerError)
				return
			}
			if inst != nil && inst.IsReadReplica() {
				httpError(w, errReplicaHoldsNoWorkloads, http.StatusConflict)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
