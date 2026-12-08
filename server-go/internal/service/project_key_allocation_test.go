package service

import (
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

func refs(keys ...string) func() string {
	next := 0
	return func() string {
		key := keys[next%len(keys)]
		next++
		return key
	}
}

func TestAllocationSkipsAKeyThatWasIssuedBefore(t *testing.T) {
	store := fakestore.NewInstances()
	store.Items["proj-live000001"] = &domain.DatabaseInstance{ProjectID: "proj-live000001"}
	store.Retired = map[string]bool{"proj-gone000001": true}
	got, err := allocateProjectIDFrom(store, refs("proj-gone000001", "proj-live000001", "proj-fresh00001"))
	if err != nil || got != "proj-fresh00001" {
		t.Fatalf("got %q, %v; want the first key nobody ever held", got, err)
	}
}

func TestAllocationRefusesWhenTheIssuedKeysCannotBeRead(t *testing.T) {
	store := fakestore.NewInstances()
	store.Err = errors.New("tombstone unreadable")
	if got, err := allocateProjectIDFrom(store, refs("proj-fresh00001")); err == nil || got != "" {
		t.Fatalf("an unreadable tombstone must refuse, got %q, %v", got, err)
	}
}

// A store that cannot say which keys were issued is refused, not treated as "none".
type storeWithoutIssuedKeys struct{ storage.InstanceStore }

func TestAllocationRefusesAStoreThatCannotSayWhichKeysWereIssued(t *testing.T) {
	_, err := allocateProjectIDFrom(storeWithoutIssuedKeys{fakestore.NewInstances()}, refs("proj-fresh00001"))
	if err == nil || !strings.Contains(err.Error(), "issued") {
		t.Fatalf("got %v, want a refusal naming the issued keys", err)
	}
}

func TestAllocationGivesUpWhenEveryDrawWasIssued(t *testing.T) {
	store := fakestore.NewInstances()
	store.Retired = map[string]bool{"proj-gone000001": true}
	if got, err := allocateProjectIDFrom(store, refs("proj-gone000001")); err == nil || got != "" {
		t.Fatalf("got %q, %v; want a refusal after the attempts", got, err)
	}
}
