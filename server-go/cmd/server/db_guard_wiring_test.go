package main

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

type bansCapableStore struct {
	storage.PlatformStore
	storage.DBBanStore
}

func TestTheBanSweeperRunsWheneverTheStoreHoldsBans(t *testing.T) {
	if banSweeperWanted(nil) {
		t.Error("no store: nothing to sweep")
	}
	if banSweeperWanted(storage.PlatformStore(nil)) {
		t.Error("no store: nothing to sweep")
	}
	if !banSweeperWanted(bansCapableStore{}) {
		t.Error("a store with bans must be swept even with dbguard off, so a stranded deny list clears")
	}
}

func TestTheBansRoutesAnswerBeforeTheirServiceIsWired(t *testing.T) {
	deps := &handlerDeps{}
	if deps.bansRoutes() == nil {
		t.Fatal("the routes must mount even without a service")
	}
	if newDBBansHandler(nil) == nil {
		t.Fatal("the handler starts unwired")
	}
}
