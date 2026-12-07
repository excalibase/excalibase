package domain

import (
	"strings"
	"testing"
	"time"
)

func at(minute int) *FlexTime {
	return &FlexTime{Time: time.Date(2026, 12, 7, 10, minute, 0, 0, time.UTC)}
}

func idsOf(instances []*DatabaseInstance) []string {
	ids := make([]string, 0, len(instances))
	for _, inst := range instances {
		ids = append(ids, inst.ProjectID)
	}
	return ids
}

func holdsNone(*DatabaseInstance) bool { return false }

func TestDependantsFirstPutsReplicasThenTheNewestDatabases(t *testing.T) {
	first := &DatabaseInstance{ProjectID: "first", CreatedAt: at(1)}
	second := &DatabaseInstance{ProjectID: "second", CreatedAt: at(2)}
	third := &DatabaseInstance{ProjectID: "third", CreatedAt: at(3)}
	undated := &DatabaseInstance{ProjectID: "undated"}
	replica := &DatabaseInstance{ProjectID: "replica", Kind: KindReadReplica, CreatedAt: at(0)}
	given := []*DatabaseInstance{first, undated, second, replica, third}

	got := idsOf(DependantsFirst(given, holdsNone))

	want := []string{"replica", "third", "second", "first", "undated"}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v: a database added to a project is deleted before the one it was added to", got, want)
		}
	}
	if given[0] != first {
		t.Fatal("the given slice was reordered")
	}
}

// The age of a row is the server's clock and may be missing: the database in its project's own namespace goes
// last whatever its age says.
func TestDependantsFirstPutsTheAppsNamespaceDatabaseLastWhateverItsAge(t *testing.T) {
	apps := &DatabaseInstance{ProjectID: "apps", CreatedAt: at(5)}
	older := &DatabaseInstance{ProjectID: "older", CreatedAt: at(1)}
	sameAge := &DatabaseInstance{ProjectID: "same-age", CreatedAt: at(5)}
	undated := &DatabaseInstance{ProjectID: "undated"}
	replica := &DatabaseInstance{ProjectID: "replica", Kind: KindReadReplica, CreatedAt: at(0)}
	holdsApps := func(inst *DatabaseInstance) bool { return inst.ProjectID == "apps" }

	got := idsOf(DependantsFirst([]*DatabaseInstance{apps, undated, older, replica, sameAge}, holdsApps))

	want := []string{"replica", "same-age", "older", "undated", "apps"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %v, want %v", got, want)
	}
}
