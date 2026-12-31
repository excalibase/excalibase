package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// runtimeThatHangs starts the functions again only after hang.
type runtimeThatHangs struct {
	stopThatHangs
	hang func()
}

func (r *runtimeThatHangs) RestartFunctionRuntime(context.Context, string) error {
	if hang := r.hang; hang != nil {
		r.hang = nil
		hang()
	}
	return nil
}

// sitesThatHang serves the sites again only after hang, and then answers err.
type sitesThatHang struct {
	fakeSiteRouter
	hang     func()
	err      error
	unrouted int
}

func (r *sitesThatHang) UnrouteProjectSites(context.Context, string) error { r.unrouted++; return nil }

func (r *sitesThatHang) RouteProjectSites(ctx context.Context, id string) error {
	if hang := r.hang; hang != nil {
		r.hang = nil
		hang()
	}
	return errors.Join(r.err, r.fakeSiteRouter.RouteProjectSites(ctx, id))
}

type newestThatHangs struct {
	fakeBackupTrigger
	hang func()
}

func (b *newestThatHangs) NewestCompletedBackup(context.Context, string) (string, error) {
	if hang := b.hang; hang != nil {
		b.hang = nil
		hang()
	}
	return "", nil
}

// scheduledUntil makes the project PENDING_DELETION with that day and backup choice; mark is its last backup's.
func (l *goesOnLab) scheduledUntil(t *testing.T, due time.Time, deleteBackups bool, mark string) {
	t.Helper()
	row, at := l.row(t), due.Add(-DeletionGracePeriod)
	row.Status, row.DeletionScheduledAt, row.DeletionDueAt = string(domain.StatusPendingDeletion), &at, &due
	row.DeletionDeleteBackups, row.PauseBackupID, row.PauseReason = deleteBackups, mark, PauseReasonDeletion
	if err := l.store.Update(row); err != nil {
		t.Fatal(err)
	}
}

func cancelLab(t *testing.T) (*goesOnLab, *cutClaimer) {
	l, claims := newGoesOnLab(t), &cutClaimer{}
	l.svc.SetOperationClaimer(claims)
	l.pauses.claimer = claims
	return l, claims
}

// A cancel hangs on one server; on another one the owner cancels and later deletes again. The first one comes back.
func TestACancelWithoutItsLeaseKeepsTheNewerDeletion(t *testing.T) {
	t.Run("hangs in the functions", func(t *testing.T) {
		sites, runtime := &sitesThatHang{}, &runtimeThatHangs{}
		cancelBesideANewerDeletion(t, sites, runtime, &runtime.hang)
		if sites.routed != 0 {
			t.Error("the sites of a project deleted again are served")
		}
	})
	t.Run("hangs in the sites", func(t *testing.T) {
		sites, runtime := &sitesThatHang{}, &runtimeThatHangs{}
		cancelBesideANewerDeletion(t, sites, runtime, &sites.hang)
	})
}

// cancelBesideANewerDeletion cancels a deletion; at hang the lease goes and the project is deleted again.
func cancelBesideANewerDeletion(t *testing.T, sites *sitesThatHang, runtime *runtimeThatHangs, hang *func()) {
	t.Helper()
	l, claims := cancelLab(t)
	l.scheduledUntil(t, time.Now().Add(DeletionGracePeriod), false, "")
	newer := time.Now().Add(DeletionGracePeriod + time.Hour)
	*hang = func() { claims.outages++; l.scheduledUntil(t, newer, true, "") }
	l.svc.SetSiteRouter(sites)
	l.svc.SetProjectWorkloadStopper(runtime)
	err := l.svc.CancelDeletion(context.Background(), graceProject)
	if got := l.row(t); got.Status != string(domain.StatusPendingDeletion) || !got.DeletionDueAt.Equal(newer) {
		t.Errorf("the newer deletion is gone: %s due %v", got.Status, got.DeletionDueAt)
	}
	if !errors.Is(err, errLeaseLost) {
		t.Errorf("the owner reads %v", err)
	}
}

// A cancel hangs in the sites and fails; on another server the owner cancelled and runs the project again.
func TestAFailedCancelWithoutItsLeaseStopsNothing(t *testing.T) {
	l, claims := cancelLab(t)
	l.scheduledUntil(t, time.Now().Add(DeletionGracePeriod), false, "")
	runtime := &runtimeThatHangs{}
	sites := &sitesThatHang{err: errors.New("sites: connection refused"), hang: func() { claims.outages++; l.pausedFor(t, "", nil) }}
	l.svc.SetSiteRouter(sites)
	l.svc.SetProjectWorkloadStopper(runtime)
	if err := l.svc.CancelDeletion(context.Background(), graceProject); err == nil {
		t.Fatal("the sites failed, the cancel did not say so")
	}
	if runtime.n != 0 || sites.unrouted != 0 {
		t.Errorf("a project that runs again was stopped: %d stops, sites offline %d", runtime.n, sites.unrouted)
	}
}

// The change of a backup choice hangs; on another server the owner cancels and deletes again, with 7 new days.
func TestABackupChoiceWithoutItsLeaseKeepsTheNewerDeletion(t *testing.T) {
	l, claims := cancelLab(t)
	newer, keep := time.Now().Add(DeletionGracePeriod), false
	l.scheduledUntil(t, time.Now().Add(24*time.Hour), true, noLastBackupMark)
	l.pauses.backups = &newestThatHangs{hang: func() { claims.outages++; l.scheduledUntil(t, newer, true, "") }}
	_, err := l.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{DeleteBackups: &keep})
	if got := l.row(t); !got.DeletionDueAt.Equal(newer) || !got.DeletionDeleteBackups || !errors.Is(err, errLeaseLost) {
		t.Errorf("err %v; the older day or choice stands again: due in %v, delete backups %v", err,
			time.Until(*got.DeletionDueAt).Round(time.Hour), got.DeletionDeleteBackups)
	}
}

// The same three with their lease do what the owner asked.
func TestACancelAndABackupChoiceWithTheirLease(t *testing.T) {
	l, _ := cancelLab(t)
	due, keep := time.Now().Add(24*time.Hour), false
	l.scheduledUntil(t, due, true, "")
	if _, err := l.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{DeleteBackups: &keep}); err != nil {
		t.Fatal(err)
	}
	if got := l.row(t); got.DeletionDeleteBackups || !got.DeletionDueAt.Equal(due) {
		t.Fatalf("backups kept: %v, due %v", !got.DeletionDeleteBackups, got.DeletionDueAt)
	}
	if err := l.svc.CancelDeletion(context.Background(), graceProject); err != nil {
		t.Fatal(err)
	}
	if got := l.row(t); got.Status != string(domain.StatusPaused) || got.DeletionDueAt != nil {
		t.Fatalf("cancelled, it reads %s due %v", got.Status, got.DeletionDueAt)
	}
}
