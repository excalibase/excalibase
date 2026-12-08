package service

import (
	"errors"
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

// Only the issued-key read fails here, so a swallowed error would hand out the key.
type issuedKeysUnreadable struct{ storage.InstanceStore }

func (issuedKeysUnreadable) DatabaseKeyEverIssued(string) (bool, error) {
	return false, errors.New("tombstone unreadable")
}

func TestAllocationRefusesWhenTheIssuedKeysCannotBeRead(t *testing.T) {
	store := issuedKeysUnreadable{fakestore.NewInstances()}
	if got, err := allocateProjectIDFrom(store, refs("proj-fresh00001")); err == nil || got != "" {
		t.Fatalf("an unreadable tombstone must refuse, got %q, %v", got, err)
	}
	if err := assertProjectIDAvailable(store, "proj-fresh00001"); err == nil {
		t.Fatal("a restore target must be refused when the tombstone cannot be read")
	}
}

func TestRestoreTargetIsRefusedWhenItsKeyWasIssued(t *testing.T) {
	store := fakestore.NewInstances()
	store.Retired = map[string]bool{"proj-gone000001": true}
	if err := assertProjectIDAvailable(store, "proj-gone000001"); !errors.Is(err, ErrProjectIDTaken) {
		t.Fatalf("got %v, want ErrProjectIDTaken", err)
	}
	if err := assertProjectIDAvailable(store, "proj-fresh00001"); err != nil {
		t.Fatalf("a key nobody held: %v", err)
	}
}

func TestAllocationGivesUpWhenEveryDrawWasIssued(t *testing.T) {
	store := fakestore.NewInstances()
	store.Retired = map[string]bool{"proj-gone000001": true}
	if got, err := allocateProjectIDFrom(store, refs("proj-gone000001")); err == nil || got != "" {
		t.Fatalf("got %q, %v; want a refusal after the attempts", got, err)
	}
}
