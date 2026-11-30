//go:build integration

package postgres

import (
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func TestParameterGroups_CRUD(t *testing.T) {
	groups := NewParameterGroups(testStore(t))
	pg := &domain.ParameterGroup{Name: "high-perf", Description: "d", Parameters: map[string]string{"max_connections": "200"}}
	if err := groups.Save(pg); err != nil {
		t.Fatal(err)
	}
	got, err := groups.FindByName("high-perf")
	if err != nil || got == nil || got.Parameters["max_connections"] != "200" || got.Description != "d" {
		t.Fatalf("find = %+v, %v", got, err)
	}
	pg.Parameters = map[string]string{"max_connections": "400"}
	if err := groups.Save(pg); err != nil {
		t.Fatal(err)
	}
	if got, _ := groups.FindByName("high-perf"); got.Parameters["max_connections"] != "400" {
		t.Fatalf("a second save did not replace: %+v", got)
	}
	if err := groups.Delete("high-perf"); err != nil {
		t.Fatal(err)
	}
	if got, err := groups.FindByName("high-perf"); err != nil || got != nil {
		t.Fatalf("after delete: %+v, %v; want nil, nil", got, err)
	}
	if err := groups.Delete("high-perf"); err != nil {
		t.Fatalf("deleting a missing group = %v, want nil", err)
	}
}

func TestParameterGroups_FindAllIsOrderedAndNeverNil(t *testing.T) {
	groups := NewParameterGroups(testStore(t))
	if all, err := groups.FindAll(); err != nil || all == nil || len(all) != 0 {
		t.Fatalf("empty list = %#v, %v", all, err)
	}
	for _, name := range []string{"b", "a", "c"} {
		if err := groups.Save(&domain.ParameterGroup{Name: name, Parameters: map[string]string{}}); err != nil {
			t.Fatal(err)
		}
	}
	all, _ := groups.FindAll()
	if len(all) != 3 || all[0].Name != "a" || all[2].Name != "c" {
		t.Fatalf("list = %+v", all)
	}
}

func TestParameterGroups_TwoReplicasServeTheSameGroups(t *testing.T) {
	store := testStore(t)
	replicaA, replicaB := NewParameterGroups(store), NewParameterGroups(store)
	if err := replicaA.Save(&domain.ParameterGroup{Name: "shared", Parameters: map[string]string{}}); err != nil {
		t.Fatal(err)
	}
	if got, _ := replicaB.FindByName("shared"); got == nil {
		t.Fatal("replica B does not see what A saved")
	}
	if err := replicaB.Delete("shared"); err != nil {
		t.Fatal(err)
	}
	if got, _ := replicaA.FindByName("shared"); got != nil {
		t.Fatal("replica A still serves a group B deleted")
	}
}

func TestParameterGroups_KeepsTimestamps(t *testing.T) {
	groups := NewParameterGroups(testStore(t))
	created := mustTime(t, "2026-11-30T01:02:03Z")
	if err := groups.Save(&domain.ParameterGroup{Name: "t", Parameters: map[string]string{}, CreatedAt: &created}); err != nil {
		t.Fatal(err)
	}
	if got, _ := groups.FindByName("t"); got.CreatedAt == nil || !got.CreatedAt.Equal(created) || got.UpdatedAt == nil {
		t.Fatalf("created = %v, updated = %v", got.CreatedAt, got.UpdatedAt)
	}
	if err := groups.Save(&domain.ParameterGroup{Name: "t", Description: "later", Parameters: map[string]string{}}); err != nil {
		t.Fatal(err)
	}
	if got, _ := groups.FindByName("t"); !got.CreatedAt.Equal(created) || got.Description != "later" {
		t.Fatalf("a second save moved the creation time: %+v", got)
	}
}

func mustTime(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}
