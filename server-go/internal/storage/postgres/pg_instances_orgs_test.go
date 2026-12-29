//go:build integration

package postgres

import (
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
		found, err := s.FindByOrgs(orgs)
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
