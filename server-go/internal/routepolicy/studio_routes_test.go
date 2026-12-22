package routepolicy

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// studioRoutes is the list Studio's test reads to check that every path it
// calls is a route of this table (EXC-1159). It sits in shared-fixtures so
// that a change to it runs both the backend and the frontend jobs.
const studioRoutes = "../../../shared-fixtures/api-routes.txt"

func renderRoutes(t *testing.T) string {
	t.Helper()
	index, err := Index()
	if err != nil {
		t.Fatal(err)
	}
	lines := make([]string, 0, len(index))
	for key := range index {
		lines = append(lines, key.Method+" "+key.Pattern)
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n") + "\n"
}

func TestStudioRouteListMatchesTheTable(t *testing.T) {
	got := renderRoutes(t)
	if *updateGolden {
		if err := os.WriteFile(studioRoutes, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	pinned, err := os.ReadFile(studioRoutes)
	if err != nil {
		t.Fatalf("read %s: %v", studioRoutes, err)
	}
	if string(pinned) != got {
		t.Errorf("%s is out of date; run: go test ./internal/routepolicy -run TestStudioRouteList -update", studioRoutes)
	}
}
