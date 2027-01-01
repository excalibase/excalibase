package service

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const bareProject = "bare"

// bareLab is a project without a database, its apps and sites recorded by keptServing.
type bareLab struct {
	*goesOnLab
	kept    *keptServing
	claimer ProjectOperationClaimer
}

func newBareLab(t *testing.T) *bareLab {
	t.Helper()
	l, kept := servingLab(t)
	if err := l.store.Create(&domain.DatabaseInstance{ProjectID: bareProject, OrgID: "org1", Status: string(domain.StatusActive), NoDatabase: true}); err != nil {
		t.Fatal(err)
	}
	b := &bareLab{goesOnLab: l, kept: kept, claimer: heedingClaimer{newInProcessOperationClaimer()}}
	l.svc.SetOperationClaimer(b.claimer)
	wait, ask := shortWorkWait, shortWorkAsk
	shortWorkWait, shortWorkAsk = 200*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { shortWorkWait, shortWorkAsk = wait, ask })
	return b
}

func (b *bareLab) bare(t *testing.T) *domain.DatabaseInstance {
	t.Helper()
	inst, err := b.store.FindByProjectID(bareProject)
	if err != nil || inst == nil {
		t.Fatalf("read the project: %v, %v", inst, err)
	}
	return inst
}

func (b *bareLab) change(t *testing.T, change func(*domain.DatabaseInstance)) {
	t.Helper()
	inst := b.bare(t)
	change(inst)
	if err := b.store.Update(inst); err != nil {
		t.Fatal(err)
	}
}

// addsItsDatabase turns the project into one with a database, the way an add does: a plain write never does.
func (b *bareLab) addsItsDatabase(t *testing.T) {
	t.Helper()
	inst := b.bare(t)
	inst.Status = string(domain.StatusProvisioning)
	if err := b.store.StartDatabaseAdd(inst, string(domain.StatusActive), 0); err != nil {
		t.Fatal(err)
	}
	inst = b.bare(t)
	inst.Status = string(domain.StatusActive)
	if err := b.store.ActivateAddedDatabase(inst, string(domain.StatusProvisioning)); err != nil {
		t.Fatal(err)
	}
}

// busy has the project held by other work and returns what ends that work.
func (b *bareLab) busy(t *testing.T) func() {
	t.Helper()
	release, claimed, err := b.claimer.Claim(context.Background(), bareProject, OperationAddDatabase)
	if err != nil || !claimed {
		t.Fatalf("hold the project: %t, %v", claimed, err)
	}
	return release
}

func (b *bareLab) remove(ctx context.Context) error {
	_, err := b.svc.ScheduleDeletion(ctx, bareProject, DeprovisionOptions{})
	return err
}

func (b *bareLab) requireUntouched(t *testing.T) {
	t.Helper()
	if len(b.kept.order) != 0 || b.kept.restarts != 0 || b.kept.resumed != 0 {
		t.Fatalf("did %v, restarted %d, started %d; want the apps never touched", b.kept.order, b.kept.restarts, b.kept.resumed)
	}
}

// leavingStopper is the caller closing the tab while the apps stop.
type leavingStopper struct {
	*keptServing
	leave func()
}

func (l leavingStopper) StopProjectWorkloads(ctx context.Context, projectID string) error {
	l.leave()
	return l.keptServing.StopProjectWorkloads(ctx, projectID)
}

func TestDeleteWithoutADatabaseClosedTab(t *testing.T) {
	t.Run("while the apps stop", func(t *testing.T) {
		b := newBareLab(t)
		ctx, leave := context.WithCancel(context.Background())
		defer leave()
		b.svc.SetProjectWorkloadStopper(leavingStopper{b.kept, leave})

		if err := b.remove(ctx); err != nil {
			t.Fatalf("ScheduleDeletion: %v", err)
		}
		if got := b.bare(t); got.Status != string(domain.StatusPendingDeletion) || got.DeletionDueAt == nil {
			t.Fatalf("the project is %s, due %v; want it scheduled", got.Status, got.DeletionDueAt)
		}
	})
	t.Run("before anything was held", func(t *testing.T) {
		b := newBareLab(t)
		ctx, leave := context.WithCancel(context.Background())
		leave()

		if err := b.remove(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v, want the caller's own end", err)
		}
		b.requireUntouched(t)
	})
	t.Run("while it waits for other work", func(t *testing.T) {
		b := newBareLab(t)
		shortWorkWait = time.Minute
		defer b.busy(t)()
		ctx, leave := context.WithTimeout(context.Background(), 30*time.Millisecond)
		defer leave()

		begun := time.Now()
		if err := b.remove(ctx); err == nil || time.Since(begun) > 10*time.Second {
			t.Fatalf("got %v after %s, want it ended with its caller", err, time.Since(begun))
		}
		b.requireUntouched(t)
	})
}

func TestDeleteWithoutADatabaseBusyStopsNothing(t *testing.T) {
	b := newBareLab(t)
	defer b.busy(t)()

	if err := b.remove(context.Background()); !errors.Is(err, ErrProjectOperationRunning) {
		t.Fatalf("got %v, want ErrProjectOperationRunning", err)
	}
	b.requireUntouched(t)
	if got := b.bare(t).Status; got != string(domain.StatusActive) {
		t.Fatalf("the project is %s, want ACTIVE", got)
	}
}

func TestDeleteWithoutADatabaseWaitsForShortWork(t *testing.T) {
	b := newBareLab(t)
	shortWorkWait = time.Minute
	release := b.busy(t)
	time.AfterFunc(30*time.Millisecond, release)

	if err := b.remove(context.Background()); err != nil {
		t.Fatalf("ScheduleDeletion: %v", err)
	}
	if got := b.bare(t).Status; got != string(domain.StatusPendingDeletion) {
		t.Fatalf("the project is %s, want PENDING_DELETION", got)
	}
}

// staleReadClaimer changes the project as its lease is asked for: what the deletion read before is out of date.
type staleReadClaimer struct {
	ProjectOperationClaimer
	change func()
}

func (c staleReadClaimer) Claim(ctx context.Context, projectID string, op ProjectOperation) (func(), bool, error) {
	c.change()
	return c.ProjectOperationClaimer.Claim(ctx, projectID, op)
}

func TestDeleteWithoutADatabaseReadsTheProjectAgainBeforeItStops(t *testing.T) {
	protected := true
	for name, tc := range map[string]struct {
		change func(*testing.T, *bareLab)
		want   error
	}{
		"protected meanwhile": {func(t *testing.T, b *bareLab) {
			b.change(t, func(i *domain.DatabaseInstance) { i.DeletionProtection = &protected })
		}, ErrDeletionProtected},
		"has a database now": {func(t *testing.T, b *bareLab) { b.addsItsDatabase(t) }, storage.ErrProjectStatusChanged},
		"builds a database now": {func(t *testing.T, b *bareLab) {
			b.change(t, func(i *domain.DatabaseInstance) { i.Status = string(domain.StatusProvisioning) })
		}, storage.ErrProjectStatusChanged},
		"scheduled by a second click": {func(t *testing.T, b *bareLab) {
			b.change(t, func(i *domain.DatabaseInstance) { i.Status = string(domain.StatusPendingDeletion) })
		}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBareLab(t)
			b.svc.SetOperationClaimer(staleReadClaimer{b.claimer, func() { tc.change(t, b) }})

			if err := b.remove(context.Background()); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			b.requireUntouched(t)
		})
	}
}

// A database build takes minutes: its project is not waited for.
func TestDeleteWithoutADatabaseDoesNotWaitForABuild(t *testing.T) {
	b := newBareLab(t)
	shortWorkWait = time.Minute
	defer b.busy(t)()
	b.svc.SetOperationClaimer(staleReadClaimer{b.claimer, func() {
		b.change(t, func(i *domain.DatabaseInstance) { i.Status = string(domain.StatusProvisioning) })
	}})

	begun := time.Now()
	if err := b.remove(context.Background()); !errors.Is(err, ErrProjectOperationRunning) || time.Since(begun) > 10*time.Second {
		t.Fatalf("got %v after %s, want ErrProjectOperationRunning at once", err, time.Since(begun))
	}
	b.requireUntouched(t)
}

func TestDeleteWithoutADatabaseMarksTheAppsThenStopsThem(t *testing.T) {
	b := newBareLab(t)
	if err := b.remove(context.Background()); err != nil {
		t.Fatal(err)
	}
	if want := []string{"mark", "stop"}; len(b.kept.order) < 2 || !slices.Equal(b.kept.order[:2], want) || b.kept.resumed != 0 {
		t.Fatalf("order %v, apps started %d; want %v first and none started", b.kept.order, b.kept.resumed, want)
	}
	// What was held is free again.
	release, claimed, err := b.claimer.Claim(context.Background(), bareProject, OperationDeletion)
	if err != nil || !claimed {
		t.Fatalf("the project is still held: %v", err)
	}
	release()
}

// actingStopper does something while the apps stop for the first time.
type actingStopper struct {
	*keptServing
	act func()
}

func (a actingStopper) StopProjectWorkloads(ctx context.Context, id string) error {
	if a.stops == 0 {
		a.act()
	}
	return a.keptServing.StopProjectWorkloads(ctx, id)
}

// protectByAnotherServer writes the protection without the project's lease, as a server of the version before does
// while the platform is being upgraded.
func (b *bareLab) protectByAnotherServer(t *testing.T) {
	t.Helper()
	b.change(t, func(i *domain.DatabaseInstance) { on := true; i.DeletionProtection = &on })
}

func TestProtectionTurnedOnWhileTheAppsStopKeepsAProjectWithoutADatabase(t *testing.T) {
	b := newBareLab(t)
	b.svc.SetProjectWorkloadStopper(actingStopper{b.kept, func() { b.protectByAnotherServer(t) }})
	err := b.remove(context.Background())
	if got := b.bare(t); !errors.Is(err, ErrDeletionProtected) || got.Status != string(domain.StatusActive) || !isProtected(got) {
		t.Fatalf("err %v, status %s, protected %t; want it refused and kept", err, got.Status, isProtected(got))
	}
	b.kept.requireBack(t)
}

// The click itself is told that the project is in use, and the deletion goes through.
func TestProtectingAProjectWithoutADatabaseWhileItIsDeletedIsRefused(t *testing.T) {
	b := newBareLab(t)
	var refused error
	b.svc.SetProjectWorkloadStopper(actingStopper{b.kept, func() { refused = b.svc.SetDeletionProtection(bareProject, true) }})
	if err := b.remove(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := b.bare(t); !errors.Is(refused, ErrProjectOperationRunning) || got.Status != string(domain.StatusPendingDeletion) || isProtected(got) {
		t.Fatalf("protect: %v, status %s, protected %t; want it refused and the project scheduled", refused, got.Status, isProtected(got))
	}
}
