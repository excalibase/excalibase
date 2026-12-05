package instancestoretest

import (
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// The contract is itself code the stores' tests run, so it is run here once against the file store: a case
// that cannot fail would otherwise pass in every package that uses it.
func TestTheContractRunsAgainstTheFileStore(t *testing.T) {
	Run(t, func(t *testing.T) Store {
		store, err := storage.NewFileSystemStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		return store
	})
}

func TestTheContractFailsAStoreThatAdmitsPastTheLimit(t *testing.T) {
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	seed(t, store, primary("src", orgOne))
	if err := store.CreateReplicaWithinLimit(replica("r1", orgOne, "src"), 1); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateReplicaWithinLimit(replica("r2", orgOne, "src"), 1); !errors.Is(err, storage.ErrReplicaLimitReached) {
		t.Fatalf("the file store admitted past the limit: %v", err)
	}
}
