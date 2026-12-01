package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// EXC-762: a retry fails closed: what it cannot audit, count or read it does not start.

func TestARetryIsRefusedWhileTheOrgOwnerIsSuspended(t *testing.T) {
	f := newRetryFixture(t)
	suspendedOwnerGuard(f.svc, "org1")

	if _, err := f.retry(); !errors.Is(err, orgguard.ErrOrgSuspended) {
		t.Fatalf("retry: %v, want ErrOrgSuspended", err)
	}
	if _, err := f.svc.RetryFailedProjectInBackground(context.Background(), f.projectID, retryActor, ""); !errors.Is(err, orgguard.ErrOrgSuspended) {
		t.Fatalf("in the background: %v, want ErrOrgSuspended", err)
	}
	assertNothingStarted(t, f)
}

func TestARefusedRetryInTheBackgroundStartsNoBuild(t *testing.T) {
	f := newRetryFixture(t)
	started := false
	f.svc.runInBackground = func(func()) { started = true }
	f.mock.Namespaces[f.namespace] = true

	if _, err := f.svc.RetryFailedProjectInBackground(context.Background(), f.projectID, retryActor, ""); !errors.Is(err, ErrRetryCleanupPending) {
		t.Fatalf("got %v, want ErrRetryCleanupPending", err)
	}
	if started {
		t.Fatal("a build was started for a refused retry")
	}
}

// brokenLedger fails the part of the ledger it is told to.
type brokenLedger struct {
	*fakestore.RetryLedger
	audit, read, record error
}

func (b brokenLedger) AppendProjectAudit(ctx context.Context, entry storage.ProjectAuditEntry) error {
	if b.audit != nil {
		return b.audit
	}
	return b.RetryLedger.AppendProjectAudit(ctx, entry)
}

func (b brokenLedger) RetryAttemptsSince(ctx context.Context, projectID string, since time.Time) ([]time.Time, error) {
	if b.read != nil {
		return nil, b.read
	}
	return b.RetryLedger.RetryAttemptsSince(ctx, projectID, since)
}

func (b brokenLedger) RecordRetryAttempt(ctx context.Context, projectID string, at time.Time) error {
	if b.record != nil {
		return b.record
	}
	return b.RetryLedger.RecordRetryAttempt(ctx, projectID, at)
}

func TestARetryThatCannotBeAuditedOrCountedDoesNotStart(t *testing.T) {
	down := errors.New("platform database down")
	cases := map[string]brokenLedger{
		"the request cannot be audited":  {audit: down},
		"the attempts cannot be read":    {read: down},
		"the attempt cannot be recorded": {record: down},
	}
	for name, broken := range cases {
		t.Run(name, func(t *testing.T) {
			f := newRetryFixture(t)
			broken.RetryLedger = f.ledger
			f.svc.SetFailedRetry(broken, broken)

			if _, err := f.retry(); !errors.Is(err, down) {
				t.Fatalf("got %v, want the ledger's failure", err)
			}
			if f.mock.Namespaces[f.namespace] || f.row(t).Status != rowFailed {
				t.Fatal("the retry left the cluster or the row changed")
			}
		})
	}
}

// The end of a build is audited as well as it can be; a ledger that fails then
// does not undo the database that was built.
func TestABuiltDatabaseStandsWhenItsClosingAuditCannotBeWritten(t *testing.T) {
	f := newRetryFixture(t)
	f.svc.SetFailedRetry(f.ledger, &auditFailsAfter{RetryLedger: f.ledger, allow: 1})

	resp, err := f.retry()
	if err != nil || resp.Status != rowActive || resp.NoDatabase {
		t.Fatalf("got %+v %v, want the built project", resp, err)
	}
}

type auditFailsAfter struct {
	*fakestore.RetryLedger
	allow int
}

func (a *auditFailsAfter) AppendProjectAudit(ctx context.Context, entry storage.ProjectAuditEntry) error {
	if a.allow <= 0 {
		return errors.New("audit unavailable")
	}
	a.allow--
	return a.RetryLedger.AppendProjectAudit(ctx, entry)
}
