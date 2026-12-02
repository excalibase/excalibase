package main

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

func TestContainerFinderOf(t *testing.T) {
	if containerFinderOf(fakestore.NewProjects()) == nil {
		t.Error("a store with containers must be returned")
	}
	if containerFinderOf(fakestore.NewInstances()) != nil {
		t.Error("a store without containers must give nil, not a typed nil")
	}
	if containerFinderOf(nil) != nil {
		t.Error("nil must give nil")
	}
}
