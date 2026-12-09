package main

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// The router finds the key lookup by asking the store; a wrapped or replaced store would silently refuse every
// key, so the production store type must answer.
var _ auth.ServiceAccountKeyLookup = (*pgstore.Store)(nil)
var _ auth.ServiceAccountLastUsedRecorder = (*pgstore.Store)(nil)

func TestAStoreWithoutAServiceAccountTableRefusesEveryKey(t *testing.T) {
	if serviceAccountKeys(&fakePlatform{}) == nil {
		t.Fatal("the matrix store has a key lookup")
	}
	if serviceAccountKeys(noKeyStore{}) != nil {
		t.Fatal("a store without a lookup must give none")
	}
}

type noKeyStore struct{ routerStores }
