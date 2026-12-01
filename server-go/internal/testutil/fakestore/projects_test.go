package fakestore

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storage/projectstoretest"
)

// The fake passes the same contract as the Postgres store.
func TestProjectsFakeFollowsTheStoreContract(t *testing.T) {
	projectstoretest.Run(t, func(*testing.T) storage.ProjectWriteStore { return NewProjects() })
}
