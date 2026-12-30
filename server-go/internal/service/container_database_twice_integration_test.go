//go:build integration

package service

import (
	"context"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

// EXC-1420: an agent may send the first add, which names no database, twice at the same moment.
func TestTwoNamelessFirstAddsAtTheSameMomentMakeOneDatabase(t *testing.T) {
	for kind, placeholder := range map[string]bool{"an empty project": false, "a project made without a database": true} {
		t.Run(kind, func(t *testing.T) {
			pg := pgstore.New(t)
			svc, _ := containerServiceOn(t, pg)
			setOrgTier(svc, "org1", domain.Standard)
			container := emptyOrPlaceholder(t, svc, pg, placeholder)

			errs := addTwiceAtOnce(svc, container)

			if (errs[0] == nil) == (errs[1] == nil) {
				t.Fatalf("answers %v and %v, want one add and one refusal", errs[0], errs[1])
			}
			t.Logf("refusal: %v%v", errs[0], errs[1])
			if held, err := pg.DatabasesInProject(context.Background(), container); err != nil || held != 1 {
				t.Fatalf("the project holds %d databases (%v), want 1", held, err)
			}
			if _, err := svc.AddContainerDatabase(context.Background(), container, testUser1, named("ledger")); err != nil {
				t.Fatalf("the second database, after the first: %v", err)
			}
		})
	}
}

// emptyOrPlaceholder is a project with no database: made empty, or made without one.
func emptyOrPlaceholder(t *testing.T, svc *ProvisioningService, pg *postgres.Store, placeholder bool) string {
	t.Helper()
	if !placeholder {
		return pgContainer(t, pg, "org1").ID
	}
	made := createWithoutDatabase(t, svc)
	held, err := pg.ProjectForDatabase(context.Background(), made.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	return held.ID
}

func addTwiceAtOnce(svc *ProvisioningService, container string) []error {
	var wait sync.WaitGroup
	start := make(chan struct{})
	errs := make([]error, 2)
	for i := range errs {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			_, errs[i] = svc.AddContainerDatabase(context.Background(), container, testUser1, addPostgres())
		}()
	}
	close(start)
	wait.Wait()
	return errs
}
