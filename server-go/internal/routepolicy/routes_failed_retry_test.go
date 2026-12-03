package routepolicy

import (
	"net/http"
	"testing"
)

// EXC-762: retrying a failed project builds infrastructure, so only an Admin
// may, and a failed MySQL project is served (its row is FAILED, not a database
// the route would reach).
func TestFailedRetryRow(t *testing.T) {
	index, err := Index()
	if err != nil {
		t.Fatalf("Index: %v", err)
	}
	row, ok := index[Key{Method: http.MethodPost, Pattern: "/api/provision/{projectId}/retry"}]
	if !ok {
		t.Fatal("POST /api/provision/{projectId}/retry is not classified")
	}
	if row.MinRole != roleAdmin || row.Auth != AuthSession || row.Owner != OwnerProjectAccess || !row.MySQL || !row.Database || row.Param != ParamProject {
		t.Errorf("row %+v: want an Admin session route bound to the project that serves MySQL", row)
	}
}
