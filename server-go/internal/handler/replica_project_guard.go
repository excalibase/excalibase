package handler

import (
	"context"
	"errors"
	"log"
	"net/http"

	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const errReplicaHoldsNoWorkloads = "a read replica holds no apps or sites; put them in a project with a primary database"

// RefuseWorkloadsOnReplica answers 409 to anything that puts a workload into a read replica's project: a
// replica refuses writes, so nothing may be deployed onto it (EXC-956). It reads what the project access gate
// already resolved, so it costs no lookup of the project row: a database path is refused when that database
// is a replica, a project (prj-) id when any database in it is, which takes one existence check. Reads and
// DELETE pass, so a workload that predates a replica can still be removed. A request the gate did not resolve,
// or a container nothing can answer for, is refused rather than let through.
func RefuseWorkloadsOnReplica(replicas storage.ContainerReplicaChecker) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !deploysWorkload(r.Method) {
				next.ServeHTTP(w, r)
				return
			}
			access := custommw.ProjectAccessFromContext(r.Context())
			if access == nil {
				log.Print("ERROR: a workload route ran before the project access gate")
				httpError(w, "the project could not be read", http.StatusInternalServerError)
				return
			}
			replica, err := targetIsReplica(r, access, replicas)
			if err != nil {
				log.Printf("ERROR: check the project for read replicas before placing a workload: %v", err)
				httpError(w, "the project could not be read", http.StatusInternalServerError)
				return
			}
			if replica {
				httpError(w, errReplicaHoldsNoWorkloads, http.StatusConflict)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// deploysWorkload is the methods that create or change a workload; a read or a delete never places one.
func deploysWorkload(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodDelete:
		return false
	}
	return true
}

func targetIsReplica(r *http.Request, access *custommw.ProjectAccess, replicas storage.ContainerReplicaChecker) (bool, error) {
	if access.Instance != nil {
		return access.Instance.IsReadReplica(), nil
	}
	if access.Container == nil {
		return false, nil
	}
	if replicas == nil {
		return false, errNoReplicaChecker
	}
	return storage.Within(r.Context(), callLookupTimeout, func(ctx context.Context) (bool, error) {
		return replicas.ContainerHoldsReplica(ctx, access.Container.ID)
	})
}

var errNoReplicaChecker = errors.New("nothing is wired to say whether a project holds read replicas")
