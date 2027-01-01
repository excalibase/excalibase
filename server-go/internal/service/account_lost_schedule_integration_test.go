//go:build integration

package service

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// losesSchedule: the write of the schedule lands, its answer does not arrive. Once.
type losesSchedule struct {
	*postgres.Store
	armed bool
}

func (l *losesSchedule) UpdateIfStatus(i *domain.DatabaseInstance, want string) error {
	err := l.Store.UpdateIfStatus(i, want)
	if err == nil && l.armed && i.Status == string(domain.StatusPendingDeletion) {
		l.armed = false
		return errors.New("driver: bad connection")
	}
	return err
}

// The answer of the schedule is lost, the customer cancels the account's deletion.
func TestACancelFindsAProjectWhoseScheduleLostItsAnswer(t *testing.T) {
	for _, nodb := range []bool{false, true} {
		t.Run(fmt.Sprintf("nodb=%t", nodb), func(t *testing.T) { lostSchedule(t, nodb) })
	}
}

func lostSchedule(t *testing.T, nodb bool) {
	ctx := context.Background()
	lab := newCancelledAccountLab(t)
	if _, err := lab.pg.DB().Exec(`UPDATE database_instances SET no_database = $1`, nodb); err != nil {
		t.Fatal(err)
	}
	lab.backups.outcome = backupStatusCompleted
	lab.svc.store = &losesSchedule{Store: lab.pg, armed: true}
	lab.accounts.RunDue(ctx)
	var queued string
	_ = lab.pg.DB().QueryRow(`SELECT queued_projects::text FROM account_deletions`).Scan(&queued)
	row, _ := lab.pg.FindByProjectID(graceProject)
	t.Logf("before the cancel: row %s, queued %s", row.Status, queued)
	if _, err := lab.accounts.Cancel(ctx, "cancel-token"); err != nil {
		t.Fatal(err)
	}
	lab.accounts.RunDue(ctx)
	row, _ = lab.pg.FindByProjectID(graceProject)
	if row.Status == string(domain.StatusPendingDeletion) {
		t.Fatalf("still scheduled after the cancel, due %v", row.DeletionDueAt)
	}
}

// A project its owner deleted before the account's deletion stays deleted after a cancel of the account.
func TestAProjectDeletedBeforeItsAccountStaysDeleted(t *testing.T) {
	ctx := context.Background()
	lab := newCancelledAccountLab(t)
	lab.backups.outcome = backupStatusCompleted
	if _, err := lab.pg.DB().Exec(`UPDATE account_deletions SET scheduled_projects = '{}'`); err != nil {
		t.Fatal(err)
	}
	if _, err := lab.svc.ScheduleDeletion(ctx, graceProject, DeprovisionOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := lab.accounts.Cancel(ctx, "cancel-token"); err != nil {
		t.Fatal(err)
	}
	if row, _ := lab.pg.FindByProjectID(graceProject); row.Status != string(domain.StatusPendingDeletion) {
		t.Fatalf("brought back: %s", row.Status)
	}
}
