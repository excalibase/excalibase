package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// A page that is out of date must not remove more, or less, than it told.
func TestDeleteNowIsRefusedWhenThePageToldTheWrongThingAboutTheLastDatabase(t *testing.T) {
	svc, store, _, first, second := legacyWithSecond(t)
	schedule := func(id string) {
		row, err := store.FindByProjectID(id)
		if err != nil {
			t.Fatal(err)
		}
		due := time.Now().Add(7 * 24 * time.Hour)
		row.Status, row.DeletionDueAt, row.DeletionScheduledAt = string(domain.StatusPendingDeletion), &due, &due
		if err := store.Update(row); err != nil {
			t.Fatal(err)
		}
	}
	check := func(when string, isLast bool) {
		for _, told := range []bool{true, false} {
			_, err := svc.admitDeleteNow(context.Background(), second, DeprovisionOptions{ExpectLastDatabase: boolRef(told)})
			if told == isLast && err != nil {
				t.Errorf("%s, told last=%t: %v, want it admitted", when, told, err)
			}
			if told != isLast && !errors.Is(err, ErrDatabasesChanged) {
				t.Errorf("%s, told last=%t: %v, want ErrDatabasesChanged", when, told, err)
			}
		}
	}
	schedule(second)
	check("another database stays", false)
	schedule(first)
	check("the other one goes too", true)
}
