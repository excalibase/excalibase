package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// EXC-1422: the database going away between two reads of one operation.

// goesAway answers the first reads and fails every one after them.
type goesAway struct {
	*fakestore.Instances
	answers int
}

func (s *goesAway) FindByProjectID(id string) (*domain.DatabaseInstance, error) {
	if s.answers == 0 {
		return nil, errStoreDown
	}
	s.answers--
	return s.Instances.FindByProjectID(id)
}

func awayAfterOne(rows ...*domain.DatabaseInstance) *goesAway {
	store := fakestore.NewInstances()
	for _, row := range rows {
		store.Items[row.ProjectID] = row
	}
	return &goesAway{Instances: store, answers: 1}
}

func TestADatabaseThatGoesAwayBetweenTwoReadsIsNotNotFound(t *testing.T) {
	ctx := context.Background()
	row := func() *domain.DatabaseInstance { return &domain.DatabaseInstance{ProjectID: "p1", OrgID: "o"} }
	reads := map[string]func() error{
		"cancel a deletion": func() error {
			return (&ProvisioningService{store: awayAfterOne(row())}).CancelDeletion(ctx, "p1")
		},
		"promotion status": func() error {
			_, err := (&ProvisioningService{store: awayAfterOne(row())}).ReadReplicaPromotion(ctx, "p1", "p2")
			return err
		},
	}
	for name, read := range reads {
		t.Run(name, func(t *testing.T) {
			if err := read(); !errors.Is(err, errStoreDown) || saysNotThere(err) {
				t.Fatalf("answered %v; want the failed read", err)
			}
		})
	}
}

func TestTheRestoresOwnReadOfTheProjectTellsDownFromGone(t *testing.T) {
	down := fakestore.NewInstances()
	down.Err = errStoreDown
	_, err := (&InPlaceRestore{instances: down}).projectRow("p1")
	if !errors.Is(err, errStoreDown) || saysNotThere(err) {
		t.Fatalf("down: %v", err)
	}
	if _, err := (&InPlaceRestore{instances: fakestore.NewInstances()}).projectRow("p1"); !saysNotThere(err) {
		t.Fatalf("gone: %v", err)
	}
}
