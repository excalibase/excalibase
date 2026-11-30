package routepolicy

import (
	"net/http"
	"testing"
)

// EXC-751: opting a database out of the weekly updates or moving its window is
// the owner's decision, not a developer's routine write.
func TestMaintenanceWindowRows(t *testing.T) {
	index, err := Index()
	if err != nil {
		t.Fatalf("Index: %v", err)
	}
	read, ok := index[Key{Method: http.MethodGet, Pattern: "/api/provision/{projectId}/maintenance-window"}]
	if !ok || read.MinRole != roleViewer {
		t.Errorf("GET: %+v", read)
	}
	write, ok := index[Key{Method: http.MethodPut, Pattern: "/api/provision/{projectId}/maintenance-window"}]
	if !ok || write.MinRole != roleAdmin || write.Note == "" {
		t.Errorf("PUT: %+v", write)
	}
}
