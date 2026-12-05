package storage_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"

	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storage/instancestoretest"
)

func TestFileSystemStorePassesTheReplicaContract(t *testing.T) {
	instancestoretest.Run(t, func(t *testing.T) instancestoretest.Store {
		store, err := storage.NewFileSystemStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		return store
	})
}

func TestAdmitReplicaRefusesARowThatIsNotAReplica(t *testing.T) {
	source := &domain.DatabaseInstance{ProjectID: "src", OrgID: "o", Status: string(domain.StatusActive)}
	items := map[string]*domain.DatabaseInstance{"src": source}
	for name, row := range map[string]*domain.DatabaseInstance{
		"a primary":                {ProjectID: "p2", OrgID: "o"},
		"a replica of itself":      {ProjectID: "r", OrgID: "o", Kind: domain.KindReadReplica, SourceProjectID: "r"},
		"a replica naming nothing": {ProjectID: "r", OrgID: "o", Kind: domain.KindReadReplica},
	} {
		if err := storage.AdmitReplica(items, row, 5); !errors.Is(err, storage.ErrReplicaSourceInvalid) {
			t.Errorf("%s: %v, want the source refused", name, err)
		}
	}
}

func TestCheckNoReplicasNamesTheSource(t *testing.T) {
	items := map[string]*domain.DatabaseInstance{
		"src": {ProjectID: "src"},
		"r1":  {ProjectID: "r1", Kind: domain.KindReadReplica, SourceProjectID: "src"},
	}
	if err := storage.CheckNoReplicas(items, "src"); !errors.Is(err, storage.ErrSourceHasReplicas) || !strings.Contains(err.Error(), "src") {
		t.Fatalf("a source with a replica: %v", err)
	}
	if err := storage.CheckNoReplicas(items, "r1"); err != nil {
		t.Fatalf("a replica has none: %v", err)
	}
}
