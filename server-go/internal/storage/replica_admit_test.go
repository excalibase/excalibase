package storage_test

import (
	"testing"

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
