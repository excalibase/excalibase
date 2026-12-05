package fakestore

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storage/instancestoretest"
)

func TestInstancesPassTheReplicaContract(t *testing.T) {
	instancestoretest.Run(t, func(*testing.T) instancestoretest.Store { return NewInstances() })
}
