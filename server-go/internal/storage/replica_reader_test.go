package storage

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func TestReplicasOfPicksOnlyThatSourcesReplicas(t *testing.T) {
	items := map[string]*domain.DatabaseInstance{
		"src":     {ProjectID: "src"},
		"r2":      {ProjectID: "r2", Kind: domain.KindReadReplica, SourceProjectID: "src"},
		"r1":      {ProjectID: "r1", Kind: domain.KindReadReplica, SourceProjectID: "src"},
		"other-r": {ProjectID: "other-r", Kind: domain.KindReadReplica, SourceProjectID: "other"},
		"plain":   {ProjectID: "plain", SourceProjectID: "src"}, // a primary never counts, whatever it names
	}
	got := ReplicasOf(items, "src")
	if len(got) != 2 || got[0].ProjectID != "r1" || got[1].ProjectID != "r2" {
		t.Fatalf("replicas = %v, want r1 then r2", got)
	}
	if len(ReplicasOf(items, "nobody")) != 0 {
		t.Fatal("a source with no replicas has none")
	}
}
