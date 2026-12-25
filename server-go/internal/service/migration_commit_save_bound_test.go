package service

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// silentSave answers nothing to SaveTransaction, whatever its context says, until it is released; only then does
// the write land, as one held by a database that went quiet does.
type silentSave struct {
	MigrationHistoryStore
	release chan struct{}
	landed  chan bool
}

func (s silentSave) SaveTransaction(_ context.Context, projectID, id, transactionID, database string) (bool, error) {
	<-s.release
	saved, err := s.MigrationHistoryStore.SaveTransaction(context.Background(), projectID, id, transactionID, database)
	s.landed <- saved
	return saved, err
}

// EXC-1297: the customer's locks are held while the transaction is saved, so the run gives up on it at its limit,
// does not commit, and a write that lands afterwards changes nothing.
func TestMigrationRun_ASilentStoreIsGivenUpOnWithoutCommit(t *testing.T) {
	env := newAsyncEnv(t)
	store := silentSave{MigrationHistoryStore: env.table, release: make(chan struct{}), landed: make(chan bool, 1)}
	env.history.table = store
	env.svc.transactionSaveLimit = 100 * time.Millisecond
	session := newFakeSession()
	session.saves = &lostRef
	env.svc.open = func(context.Context, *domain.DatabaseInstance) (migrationSession, error) { return session, nil }
	rec, err := env.apply("V1", "SELECT 1", true)
	if err != nil {
		t.Fatal(err)
	}

	awaitCondition(t, "the run to give up on the save", func() bool { return env.record(rec.ID).Status != migrationStatusRunning })
	close(store.release)

	if <-store.landed {
		t.Error("the late write changed a settled record")
	}
	got := env.record(rec.ID)
	if got.Status != migrationStatusFailed || got.ErrorMessage != errCommitNotRecorded.Error() || got.TransactionID != "" {
		t.Errorf("record = %+v", got)
	}
}

func TestMigrationService_TheTransactionIsGivenFiveSeconds(t *testing.T) {
	if got := newAsyncEnv(t).svc.transactionSaveLimit; got != 5*time.Second {
		t.Errorf("limit = %s", got)
	}
}
