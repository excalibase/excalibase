package main

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/handler"

	"github.com/excalibase/provisioning-poc/internal/config"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// The real platform store must keep the review tables, or the staff routes are silently unmounted.
var _ handler.BehaviourReviews = (*pgstore.Store)(nil)

func TestNewAdminBehaviourHandler_NeedsAStoreWithReviews(t *testing.T) {
	if newAdminBehaviourHandler(config.AppConfig{}, struct{}{}) != nil {
		t.Fatal("a store without review tables mounts nothing")
	}
	if newAdminBehaviourHandler(config.AppConfig{}, matrixReviews{}) == nil {
		t.Fatal("a store with reviews mounts the routes")
	}
}
