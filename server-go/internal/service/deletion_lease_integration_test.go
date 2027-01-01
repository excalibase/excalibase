//go:build integration

package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

// The server whose job holds the project dies: while it lives everybody is told busy, then the project is free by itself.
func TestAServerThatDiesFreesItsProject(t *testing.T) {
	ctx := context.Background()
	one, url := pgstore.NewWithURL(t)
	two, err := postgres.New(url)
	if err != nil {
		t.Fatal(err)
	}
	defer two.Close()
	if _, got, err := NewAdvisoryOperationClaimer(two.LifecycleLock).Claim(ctx, graceProject, OperationPause); err != nil || !got {
		t.Fatal(err)
	}
	svc := &ProvisioningService{store: one}
	svc.SetOperationClaimer(NewAdvisoryOperationClaimer(one.LifecycleLock))
	saveActiveProject(t, svc, graceProject)
	if err := svc.SetDeletionProtection(graceProject, true); !errors.Is(err, ErrProjectOperationRunning) {
		t.Fatalf("while it is held: %v", err)
	}
	if _, err := one.DB().Exec(`SELECT pg_terminate_backend(pid) FROM pg_locks WHERE locktype = 'advisory' AND pid <> pg_backend_pid()`); err != nil {
		t.Fatal(err)
	}
	from := time.Now()
	for err = errors.New("x"); err != nil && time.Since(from) < 10*time.Second; time.Sleep(20 * time.Millisecond) {
		err = svc.SetDeletionProtection(graceProject, true)
	}
	t.Logf("free after %s: %v", time.Since(from).Round(time.Millisecond), err)
	if err != nil {
		t.Fatal(err)
	}
}

// A quiet project takes the protection on and off; a scheduled or recorded delete refuses both with the sentence.
func TestProtectionOnAQuietProjectIsQuick(t *testing.T) {
	ctx := context.Background()
	lab := newCancelledAccountLab(t)
	lab.backups.outcome = backupStatusCompleted
	var worst time.Duration
	for i := range 40 {
		from := time.Now()
		if err := lab.svc.SetDeletionProtection(graceProject, i%2 == 0); err != nil {
			t.Fatal(err)
		}
		worst = max(worst, time.Since(from))
	}
	t.Logf("40 clicks, the slowest %s", worst.Round(time.Millisecond))
	if _, err := lab.pg.DB().Exec(`UPDATE database_instances SET status='PAUSED', pause_reason='deletion', deletion_scheduled_at=now()`); err != nil {
		t.Fatal(err)
	}
	if err := lab.svc.SetDeletionProtection(graceProject, true); !errors.Is(err, ErrScheduledForDeletion) {
		t.Fatalf("recorded: %v", err)
	}
	if _, err := lab.svc.ScheduleDeletion(ctx, graceProject, DeprovisionOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, on := range []bool{true, false} {
		if err := lab.svc.SetDeletionProtection(graceProject, on); !errors.Is(err, ErrScheduledForDeletion) {
			t.Fatalf("scheduled: %v", err)
		}
	}
	if err := lab.svc.CancelDeletion(ctx, graceProject); err != nil {
		t.Fatal(err)
	}
	if row, _ := lab.pg.FindByProjectID(graceProject); row.Status != string(domain.StatusPaused) || !isProtected(row) {
		t.Fatalf("after the cancel: %s protected %t", row.Status, isProtected(row))
	}
}

// lateStore lets a click on "protect" happen between a pass's read of the row and its write.
type lateStore struct {
	*postgres.Store
	click func()
}

func (l *lateStore) FindByProjectID(id string) (*domain.DatabaseInstance, error) {
	row, err := l.Store.FindByProjectID(id)
	if f := l.click; f != nil {
		l.click = nil
		f()
	}
	return row, err
}

// A click on "protect" between a pass's read of the row and its write is refused or stands.
func TestALatePassLeavesTheProtection(t *testing.T) {
	lab := newCancelledAccountLab(t)
	claims := NewAdvisoryOperationClaimer(lab.pg.LifecycleLock)
	lab.svc.SetOperationClaimer(claims)
	var told error
	rows := &lateStore{Store: lab.pg, click: func() { told = lab.svc.SetDeletionProtection(graceProject, true) }}
	sweep := &MySQLBackupScheduleSweep{instances: rows, claimer: claims}
	if err := sweep.record(context.Background(), graceProject, "0 3 * * *"); err != nil {
		t.Fatal(err)
	}
	row, _ := lab.pg.FindByProjectID(graceProject)
	t.Logf("the click: %v; protected %t, schedule %s", told, isProtected(row), row.BackupSchedule)
	if told == nil && !isProtected(row) {
		t.Fatal("told yes, and the protection is off")
	}
}

// Protect and delete at once, 7 days and now, with and without a database: never both yes.
func TestProtectAndDeleteClickedTogetherNeverBothSayYes(t *testing.T) {
	for _, way := range []string{"7days", "now"} {
		for _, noDatabase := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s nodb=%t", way, noDatabase), func(t *testing.T) { clickedTogether(t, way, noDatabase) })
		}
	}
}

func clickedTogether(t *testing.T, way string, noDatabase bool) {
	t.Helper()
	lab := newCancelledAccountLab(t)
	lab.backups.outcome = backupStatusCompleted
	claims := NewAdvisoryOperationClaimer(lab.pg.LifecycleLock)
	lab.svc.SetOperationClaimer(claims)
	lab.pauses.claimer = claims
	told := map[string]int{}
	for i := range 40 {
		id := fmt.Sprintf("race-%d", i)
		saveActiveProject(t, lab.svc, id)
		if _, err := lab.pg.DB().Exec(`UPDATE database_instances SET deletion_protection=false, no_database=$2 WHERE project_id=$1`, id, noDatabase); err != nil {
			t.Fatal(err)
		}
		protected, deleted := bothClicks(lab, id, way, time.Duration(i%8)*time.Millisecond)
		row, _ := lab.pg.FindByProjectID(id)
		going := row == nil || row.Status == "PENDING_DELETION" || row.Status == "DELETING"
		switch {
		case protected == nil && (deleted == nil || going):
			told["both"]++
		case protected == nil:
			told["protected"]++
		case deleted == nil:
			told["deleted"]++
		}
	}
	t.Logf("%v", told)
	if told["both"] > 0 {
		t.Fail()
	}
}

// bothClicks sends the protection and the delete of one project at once, the protection wait later.
func bothClicks(lab cancelledAccountLab, id, way string, wait time.Duration) (protected, deleted error) {
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		time.Sleep(wait)
		protected = lab.svc.SetDeletionProtection(id, true)
	}()
	go func() {
		defer wg.Done()
		if way == "now" {
			deleted = lab.svc.DeprovisionWithOptions(context.Background(), id, DeprovisionOptions{})
		} else {
			_, deleted = lab.svc.ScheduleDeletion(context.Background(), id, DeprovisionOptions{})
		}
	}()
	wg.Wait()
	return protected, deleted
}
