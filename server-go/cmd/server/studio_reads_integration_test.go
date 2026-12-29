//go:build integration

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
	"github.com/excalibase/provisioning-poc/internal/testutil/querycount"
)

// countedWorld is the real router over a real platform database, with every statement it sends counted.
func countedWorld(t *testing.T) (*pgWorld, *querycount.Counter) {
	t.Helper()
	_, dsn := pgstore.NewWithURL(t)
	relayed, counter := querycount.Relay(t, dsn)
	store, err := postgres.Open(relayed, 10, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return newPGWorldOn(t, store), counter
}

// statementsOf is how many statements one read of path runs: the least of a few, since a write the platform
// does now and then (a last-seen mark) is not part of the read.
func (w *pgWorld) statementsOf(counter *querycount.Counter, token, path string) int64 {
	w.t.Helper()
	counts := []int64{}
	for range 3 {
		var code int
		var body string
		counts = append(counts, counter.Of(func() { code, body = w.call(token, http.MethodGet, path, "") }))
		if code != http.StatusOK {
			w.t.Fatalf("GET %s: %d %s", path, code, body)
		}
	}
	return slices.Min(counts)
}

// studioWorld is one owner with an organization holding the given number of projects, each with a database.
func studioWorld(t *testing.T, projects int) (w *pgWorld, counter *querycount.Counter, token, org string, first pgProject) {
	t.Helper()
	w, counter = countedWorld(t)
	owner := w.signUp("studio-owner")
	org = w.createOrg(owner, "studio-org")
	if _, err := w.store.DB().Exec(`UPDATE orgs SET tier = 'ENTERPRISE' WHERE id = $1`, org); err != nil {
		t.Fatal(err)
	}
	for i := range projects {
		made := w.project(owner, org, fmt.Sprintf("p%03d", i))
		if i == 0 {
			first = made
		}
	}
	return w, counter, owner.session, org, first
}

// The project list is read on every page of Studio: it must not ask the database once per project.
func TestProjectListQueriesDoNotGrowWithProjects(t *testing.T) {
	w, counter, token, org, _ := studioWorld(t, 2)
	few := w.statementsOf(counter, token, "/api/projects")
	owner := w.persons["studio-owner"]
	for i := range 6 {
		w.project(owner, org, fmt.Sprintf("more%d", i))
	}
	w.setup(token, http.MethodPost, "/api/projects", jsonOf(map[string]string{"orgId": org, "name": "empty"}), http.StatusCreated)

	many := w.statementsOf(counter, token, "/api/projects")

	if many != few {
		t.Fatalf("GET /api/projects ran %d statements for 2 projects and %d for 9", few, many)
	}
	_, body := w.call(token, http.MethodGet, "/api/projects", "")
	var listed []struct {
		Name     string           `json:"name"`
		Services []map[string]any `json:"services"`
	}
	if err := json.Unmarshal([]byte(body), &listed); err != nil || len(listed) != 9 {
		t.Fatalf("listed %d projects: %v", len(listed), err)
	}
	for _, project := range listed {
		want := 1
		if project.Name == "empty" {
			want = 0
		}
		if project.Services == nil || len(project.Services) < want {
			t.Fatalf("project %s lists services %v", project.Name, project.Services)
		}
	}
}
