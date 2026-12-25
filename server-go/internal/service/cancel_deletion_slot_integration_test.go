//go:build integration

package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

// EXC-1261: on a plan of one project, cancelling a deletion must not count the project against itself.

func cancelSlotService(t *testing.T) (*ProvisioningService, *postgres.Store) {
	t.Helper()
	pg := pgstore.New(t)
	svc, _ := containerServiceOn(t, pg)
	svc.SetDeletionPauser(&stoppingPauser{store: pg})
	svc.SetRetainedBackupStore(fakestore.NewRetainedBackups())
	svc.SetBackupPurger(newTestPurger(newFakeObjectDeleter()))
	return svc, pg
}

func newProject(t *testing.T, svc *ProvisioningService, name string) string {
	t.Helper()
	resp, err := svc.Provision(context.Background(), domain.ProvisioningRequest{
		ProjectName: name, OrgID: "org1", OwnerID: testUser1, DBType: domain.PostgreSQL, PostgresVersion: "17"})
	if err != nil || resp.Status != rowActive {
		t.Fatalf("create %s: %+v %v", name, resp, err)
	}
	return resp.ProjectID
}

// twoDatabases is a project with its first database and one added to it.
func twoDatabases(t *testing.T, svc *ProvisioningService, pg *postgres.Store, native bool) (first, second string) {
	t.Helper()
	if native {
		container := pgContainer(t, pg, "org1")
		return addToContainer(t, svc, container.ID).ProjectID, addToContainer(t, svc, container.ID).ProjectID
	}
	first = newProject(t, svc, "saved")
	container, err := pg.ProjectForDatabase(context.Background(), first)
	if err != nil {
		t.Fatalf("container: %v", err)
	}
	return first, addToContainer(t, svc, container.ID).ProjectID
}

func scheduleForCancel(t *testing.T, svc *ProvisioningService, pg *postgres.Store, projectID string) {
	t.Helper()
	unprotect(t, pg, projectID)
	if _, err := svc.ScheduleDeletion(context.Background(), projectID, DeprovisionOptions{}); err != nil {
		t.Fatalf("schedule %s: %v", projectID, err)
	}
}

func cancelAll(t *testing.T, svc *ProvisioningService, pg *postgres.Store, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if err := svc.CancelDeletion(context.Background(), id); err != nil {
			t.Fatalf("cancel %s: %v", id, err)
		}
		if row, _ := pg.FindByProjectID(id); row.Status != string(domain.StatusPaused) {
			t.Fatalf("%s is %s after the cancel, want PAUSED", id, row.Status)
		}
	}
	if held, err := pg.CountOrgProjects("org1"); err != nil || held != 1 {
		t.Fatalf("slots %d %v, want the one the project holds", held, err)
	}
}

// The case seen on staging: one of two databases deleted while the project keeps running, on a full plan.
// The plan of one project, and a plan of two with both in use.
func TestCancellingOneDatabaseOfARunningProjectOnAFullPlan(t *testing.T) {
	for _, limit := range []int{1, 2} {
		t.Run(fmt.Sprintf("limit %d", limit), func(t *testing.T) {
			svc, pg := cancelSlotService(t)
			svc.SetProjectCap(func(context.Context, domain.TierType) (int, bool) { return limit, true })
			_, second := twoDatabases(t, svc, pg, false)
			for i := 1; i < limit; i++ {
				newProject(t, svc, fmt.Sprintf("other-%d", i))
			}
			scheduleForCancel(t, svc, pg, second)

			if err := svc.CancelDeletion(context.Background(), second); err != nil {
				t.Fatalf("cancel: %v", err)
			}

			if held, err := pg.CountOrgProjects("org1"); err != nil || held != limit {
				t.Fatalf("slots %d %v, want %d", held, err, limit)
			}
		})
	}
}

func TestCancellingADeletionNeverNeedsASecondSlotForTheSameProject(t *testing.T) {
	t.Parallel()
	for _, native := range []bool{false, true} {
		kind := map[bool]string{false: "mirrored", true: "native"}[native]
		for name, run := range map[string]func(*testing.T, *ProvisioningService, *postgres.Store, string, string){
			"second deleted": func(t *testing.T, svc *ProvisioningService, pg *postgres.Store, _, second string) {
				scheduleForCancel(t, svc, pg, second)
				cancelAll(t, svc, pg, second)
			},
			"both deleted, first cancelled first": func(t *testing.T, svc *ProvisioningService, pg *postgres.Store, first, second string) {
				scheduleForCancel(t, svc, pg, second)
				scheduleForCancel(t, svc, pg, first)
				cancelAll(t, svc, pg, first, second)
			},
			"both deleted, second cancelled first": func(t *testing.T, svc *ProvisioningService, pg *postgres.Store, first, second string) {
				scheduleForCancel(t, svc, pg, second)
				scheduleForCancel(t, svc, pg, first)
				cancelAll(t, svc, pg, second, first)
			},
			"both deleted, cancelled at the same moment": func(t *testing.T, svc *ProvisioningService, pg *postgres.Store, first, second string) {
				scheduleForCancel(t, svc, pg, second)
				scheduleForCancel(t, svc, pg, first)
				for i, err := range cancelTogether(svc, first, second) {
					if err != nil {
						t.Fatalf("cancel %d: %v", i, err)
					}
				}
				cancelAll(t, svc, pg)
			},
		} {
			t.Run(kind+"/"+name, func(t *testing.T) {
				svc, pg := cancelSlotService(t)
				first, second := twoDatabases(t, svc, pg, native)
				run(t, svc, pg, first, second)
			})
		}
	}
}

func cancelTogether(svc *ProvisioningService, ids ...string) []error {
	errs := make([]error, len(ids))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs[i] = svc.CancelDeletion(context.Background(), id)
		}()
	}
	close(start)
	wg.Wait()
	return errs
}

func TestCancellingTheDeletionOfAOneDatabaseOrEmptyProject(t *testing.T) {
	svc, pg := cancelSlotService(t)
	only := newProject(t, svc, "saved")
	scheduleForCancel(t, svc, pg, only)
	cancelAll(t, svc, pg, only)

	svc, pg = cancelSlotService(t)
	empty := createWithoutDatabase(t, svc).ProjectID
	scheduleForCancel(t, svc, pg, empty)
	if err := svc.CancelDeletion(context.Background(), empty); err != nil {
		t.Fatalf("cancel the empty project: %v", err)
	}
}

// A real second project keeps the slot: the refusal names it, not the one being saved, and says by when.
func TestCancelRefusedForARealSecondProjectNamesItAndTheDate(t *testing.T) {
	svc, pg := cancelSlotService(t)
	now := time.Date(2026, 12, 24, 16, 28, 0, 0, time.UTC)
	svc.SetDeletionClock(func() time.Time { return now })
	saved := newProject(t, svc, "saved")
	scheduleForCancel(t, svc, pg, saved)
	newProject(t, svc, "newer")

	err := svc.CancelDeletion(context.Background(), saved)

	if !errors.Is(err, storage.ErrOrgProjectLimitReached) {
		t.Fatalf("cancel = %v, want the plan refusal", err)
	}
	for _, want := range []string{`"newer"`, "before 31 December 2026 16:28 UTC", "cancel the deletion again"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q does not say %q", err, want)
		}
	}
	if strings.Contains(err.Error(), `"saved"`) {
		t.Errorf("refusal %q names the project being saved", err)
	}
}

func TestTwoProjectsCancelledAtTheSameMomentGetOneSlot(t *testing.T) {
	svc, pg := cancelSlotService(t)
	older := newProject(t, svc, "older")
	scheduleForCancel(t, svc, pg, older)
	newer := newProject(t, svc, "newer")
	scheduleForCancel(t, svc, pg, newer)

	errs := cancelTogether(svc, older, newer)

	refused := 0
	for _, err := range errs {
		switch {
		case errors.Is(err, storage.ErrOrgProjectLimitReached):
			refused++
		case err != nil:
			t.Fatalf("cancel: %v", err)
		}
	}
	if held, _ := pg.CountOrgProjects("org1"); refused != 1 || held != 1 {
		t.Fatalf("errs %v, slots %d, want one admitted and one refused", errs, held)
	}
}
