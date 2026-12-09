package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// commitsThenFails stores the first insert and still reports an error, as a lost reply does.
type commitsThenFails struct {
	MigrationHistoryStore
	failed bool
}

func (c *commitsThenFails) Insert(ctx context.Context, record domain.MigrationRecord) (bool, error) {
	inserted, err := c.MigrationHistoryStore.Insert(ctx, record)
	if !c.failed {
		c.failed = true
		return inserted, errors.New("reply lost")
	}
	return inserted, err
}

// hangsUntilCancelled never answers until its context ends.
type hangsUntilCancelled struct{ MigrationHistoryStore }

func (hangsUntilCancelled) Insert(ctx context.Context, _ domain.MigrationRecord) (bool, error) {
	<-ctx.Done()
	return false, ctx.Err()
}

func newRetryService(store MigrationHistoryStore) *MigrationService {
	svc := NewMigrationService(nil, nil, NewMigrationHistory(store, "/nonexistent"))
	svc.recordBackoff = time.Millisecond
	return svc
}

func TestRecordWithRetry_ARetryAfterALostReplyWritesNoSecondRecord(t *testing.T) {
	memory := NewMemoryMigrationHistoryStore()
	svc := newRetryService(&commitsThenFails{MigrationHistoryStore: memory})
	record := &domain.MigrationRecord{ProjectID: "p", Version: "V1", Checksum: "abc", Status: migrationStatusApplied}
	if err := svc.recordWithRetry(context.Background(), time.Unix(1700000000, 5), record); err != nil {
		t.Fatal(err)
	}
	rows, _ := memory.List(context.Background(), "p")
	if len(rows) != 1 || rows[0].ID != record.ID {
		t.Fatalf("rows = %+v, record id %q; want exactly one row holding the record's id", rows, record.ID)
	}
}

func TestRecordWithRetry_AnotherRecordWithTheSameIDDoesNotCountAsSaved(t *testing.T) {
	memory := NewMemoryMigrationHistoryStore()
	now := time.Unix(1700000000, 5)
	other := &domain.MigrationRecord{ProjectID: "p", Version: "V0", Checksum: "zzz", Status: migrationStatusApplied}
	if err := NewMigrationHistory(memory, "/nonexistent").Record(context.Background(), now, other); err != nil {
		t.Fatal(err)
	}
	record := &domain.MigrationRecord{ProjectID: "p", Version: "V1", Checksum: "abc", Status: migrationStatusApplied}
	if err := newRetryService(memory).recordWithRetry(context.Background(), now, record); err != nil {
		t.Fatal(err)
	}
	rows, _ := memory.List(context.Background(), "p")
	if len(rows) != 2 || record.ID == other.ID {
		t.Fatalf("rows = %+v; want both records under distinct ids", rows)
	}
}

func TestRecordWithRetry_EachAttemptHasItsOwnTimeout(t *testing.T) {
	svc := newRetryService(hangsUntilCancelled{NewMemoryMigrationHistoryStore()})
	svc.recordTimeout = 20 * time.Millisecond
	started := time.Now()
	err := svc.recordWithRetry(context.Background(), time.Now(), &domain.MigrationRecord{ProjectID: "p"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want a deadline", err)
	}
	if took := time.Since(started); took > 5*time.Second {
		t.Fatalf("took %s with a 20ms budget per attempt", took)
	}
}

// commitsThenFailsAndListFails stores the first insert but loses the reply, and then cannot list once.
type commitsThenFailsAndListFails struct {
	commitsThenFails
	listFailures int
}

func (c *commitsThenFailsAndListFails) List(ctx context.Context, projectID string) ([]domain.MigrationRecord, error) {
	if c.listFailures > 0 {
		c.listFailures--
		return nil, errors.New("database flaky")
	}
	return c.MigrationHistoryStore.List(ctx, projectID)
}

func TestRecordWithRetry_AFailedListDuringARetryNeverWritesASecondRecord(t *testing.T) {
	memory := NewMemoryMigrationHistoryStore()
	store := &commitsThenFailsAndListFails{commitsThenFails: commitsThenFails{MigrationHistoryStore: memory}, listFailures: 1}
	svc := newRetryService(store)
	record := &domain.MigrationRecord{ProjectID: "p", Version: "V1", Checksum: "abc", Status: migrationStatusApplied}
	if err := svc.recordWithRetry(context.Background(), time.Unix(1700000000, 5), record); err != nil {
		t.Fatal(err)
	}
	rows, _ := memory.List(context.Background(), "p")
	if len(rows) != 1 || rows[0].ID != record.ID {
		t.Fatalf("rows = %+v, record id %q; want exactly one row", rows, record.ID)
	}
}
