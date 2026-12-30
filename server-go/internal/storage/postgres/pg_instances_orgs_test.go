//go:build integration

package postgres

import (
	"context"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func TestFindByOrgsAnswersOnlyThoseOrgs(t *testing.T) {
	s := testStore(t)
	for id, org := range map[string]string{"a1": "org-a", "a2": "org-a", "b1": "org-b", "c1": "org-c"} {
		if err := s.Create(&domain.DatabaseInstance{ProjectID: id, ProjectName: id, OrgID: org, DBType: domain.PostgreSQL,
			Tier: domain.Free, Namespace: org + "-" + id, Status: "ACTIVE"}); err != nil {
			t.Fatal(err)
		}
	}
	ids := func(orgs ...string) []string {
		found, err := s.FindByOrgs(context.Background(), orgs)
		if err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for _, inst := range found {
			out = append(out, inst.ProjectID)
		}
		slices.Sort(out)
		return out
	}

	if got := ids("org-a", "org-c"); !slices.Equal(got, []string{"a1", "a2", "c1"}) {
		t.Fatalf("org-a and org-c: %v", got)
	}
	for name, orgs := range map[string][]string{"an unknown org": {"org-x"}, "no org": {}, "an empty id": {""}, "a quote": {"org-a' OR '1'='1"}} {
		if got := ids(orgs...); len(got) != 0 {
			t.Errorf("%s lists %v", name, got)
		}
	}
}

func TestFindByOrgsKeepsItsOrderWhenAStatusChanges(t *testing.T) {
	s := testStore(t)
	want := []string{}
	for i := range 9 {
		id := string(rune('i'-i)) + "-db"
		want = append(want, id)
		if err := s.Create(&domain.DatabaseInstance{ProjectID: id, ProjectName: id, OrgID: "org-a", DBType: domain.PostgreSQL,
			Tier: domain.Free, Namespace: "org-a-" + id, Status: "ACTIVE"}); err != nil {
			t.Fatal(err)
		}
		mustExec(t, s, `UPDATE database_instances SET created_at = to_timestamp($2) WHERE project_id = $1`, id, 1000+i)
	}

	for _, status := range []string{"ACTIVE", "PAUSING", "PAUSED", "RESUMING", "ACTIVE"} {
		mustExec(t, s, `UPDATE database_instances SET status = $2 WHERE project_id = $1`, want[3], status)

		if got := listedIDs(t, s, "org-a"); !slices.Equal(got, want) {
			t.Errorf("with one database %s the list is %v, want %v", status, got, want)
		}
	}
}

func TestServicesOfOrgListsAppsAndSitesToo(t *testing.T) {
	s := testStore(t)
	if err := s.Create(&domain.DatabaseInstance{ProjectID: "db-1", ProjectName: "db-1", OrgID: "org-a", DBType: domain.PostgreSQL,
		Tier: domain.Free, Namespace: "org-a-db-1", Status: "ACTIVE"}); err != nil {
		t.Fatal(err)
	}
	mustExec(t, s, `INSERT INTO apps (project_id, id, name, status, version, doc, container_id, created_at)
		VALUES ('db-1', 'a1', 'api', 'RUNNING', 1, '{"tier":"FREE","replicas":1}'::jsonb,
		(SELECT container_id FROM database_instances WHERE project_id = 'db-1'), now())`)
	mustExec(t, s, `INSERT INTO sites (id, project_id, name, hostname, created_by, container_id)
		VALUES ('s1', 'db-1', 'web', 'h.services.test', 'u-1', (SELECT container_id FROM database_instances WHERE project_id = 'db-1'))`)
	var container string
	if err := s.db.QueryRow(`SELECT container_id FROM database_instances WHERE project_id = 'db-1'`).Scan(&container); err != nil {
		t.Fatal(err)
	}

	got, err := s.ServicesOfOrg(t.Context(), "org-a")

	kinds := []string{}
	for _, service := range got[container] {
		kinds = append(kinds, string(service.Kind)+" "+service.Name)
	}
	slices.Sort(kinds)
	if err != nil || !slices.Equal(kinds, []string{"app api", "database db-1", "site web"}) {
		t.Fatalf("the project holds %v (%v)", kinds, err)
	}
	alone, err := s.ServicesOfProject(t.Context(), container)
	if err != nil || !slices.Equal(got[container], alone) {
		t.Fatalf("the org read %v and the project read %v differ (%v)", got[container], alone, err)
	}
}

// Four databases created at the same moment and four without a time: the oldest first, those without a time last,
// equal ones by id, whatever happens to one of them.
func TestFindByOrgsKeepsOneOrderForEqualAndEmptyTimes(t *testing.T) {
	s := testStore(t)
	want := []string{"z-first", "a-equal", "b-equal", "c-equal", "d-equal", "a-none", "b-none", "c-none", "d-none"}
	seconds := map[string]any{"z-first": 100}
	for _, id := range want[1:5] {
		seconds[id] = 5000
	}
	for _, id := range []string{"d-none", "b-equal", "z-first", "a-none", "d-equal", "c-none", "a-equal", "b-none", "c-equal"} {
		if err := s.Create(&domain.DatabaseInstance{ProjectID: id, ProjectName: id, OrgID: "org-a", DBType: domain.PostgreSQL,
			Tier: domain.Free, Namespace: "org-a-" + id, Status: "ACTIVE"}); err != nil {
			t.Fatal(err)
		}
		mustExec(t, s, `UPDATE database_instances SET created_at = to_timestamp($2::float8) WHERE project_id = $1`, id, seconds[id])
	}

	for _, changed := range []string{"b-equal", "c-none"} {
		for _, status := range []string{"ACTIVE", "PAUSING", "PAUSED", "ACTIVE"} {
			mustExec(t, s, `UPDATE database_instances SET status = $2 WHERE project_id = $1`, changed, status)
			if got := listedIDs(t, s, "org-a"); !slices.Equal(got, want) {
				t.Errorf("with %s %s the list is %v, want %v", changed, status, got, want)
			}
		}
	}
}

func listedIDs(t *testing.T, s *Store, org string) []string {
	t.Helper()
	found, err := s.FindByOrgs(context.Background(), []string{org})
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, inst := range found {
		ids = append(ids, inst.ProjectID)
	}
	return ids
}
