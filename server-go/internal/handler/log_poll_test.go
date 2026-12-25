package handler

import (
	"strings"
	"testing"
)

// EXC-1266: a live-tail poll says so with ?after, the time of its last line.
func TestGetLogsTakesAPollsLastLineTime(t *testing.T) {
	r, store, mock := fullRouterWithOpsRoutes(t)
	seedInstance(store, mock)
	mock.PodLogs["org1-test-db/test-db-postgres-1"] = "log line 1"

	if w := doRequest(r, "GET", "/api/provision/test-db/logs?after=1798103548000", ""); w.Code != 200 || !strings.Contains(w.Body.String(), "log line 1") {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
	if len(mock.PodLogSinceSeconds) != 1 || mock.PodLogSinceSeconds[0] > 3600 {
		t.Fatalf("windows = %v", mock.PodLogSinceSeconds)
	}
	for _, bad := range []string{"after=now", "after=-1", "after=0"} {
		if w := doRequest(r, "GET", "/api/provision/test-db/logs?"+bad, ""); w.Code != 400 {
			t.Errorf("%s: got %d, want 400", bad, w.Code)
		}
	}
}
