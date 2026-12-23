//go:build integration

package service

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

// EXC-1172 against a real platform database: a run cut off between two writes, or after a write whose reply
// was lost, must not leave the project in a state it was never meant to be in.

// cutAtBuildStart stops the run at the write that would record the project as building: that write and every
// one after it are refused, as none of them reaches the database once the process has stopped. The sequence
// is the memory of it, because a rolled back transaction does not roll a sequence back.
const cutAtBuildStart = `
CREATE SEQUENCE cut_off;
CREATE FUNCTION cut_off_writes() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	IF (SELECT is_called FROM cut_off) THEN
		RAISE EXCEPTION 'the process has stopped';
	END IF;
	IF NEW.status = 'PROVISIONING' AND OLD.status <> 'PROVISIONING' THEN
		PERFORM nextval('cut_off');
		RAISE EXCEPTION 'the process has stopped';
	END IF;
	RETURN NEW;
END $$;
CREATE TRIGGER cut_off_writes BEFORE UPDATE ON database_instances FOR EACH ROW EXECUTE FUNCTION cut_off_writes();`

type cutOffFixture struct {
	pg   *postgres.Store
	raw  *sql.DB
	mock *k8s.MockClient
	svc  *ProvisioningService
	now  *time.Time
}

func newCutOffFixture(t *testing.T) *cutOffFixture {
	t.Helper()
	pg, dsn := pgstore.NewWithURL(t)
	raw, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	mock := k8s.NewMockClient()
	mock.WildcardPodReady = true
	mock.AutoReconcileClusters = true
	mock.Capacity = roomyNodes(5)
	mock.WildcardSecret = map[string][]byte{"username": []byte("app"), "password": []byte("testpassword123"), "dbname": []byte("app")}
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	return &cutOffFixture{pg: pg, raw: raw, mock: mock, svc: retryServiceOn(t, pg, mock, &now), now: &now}
}

func (f *cutOffFixture) exec(t *testing.T, statement string) {
	t.Helper()
	if _, err := f.raw.Exec(statement); err != nil {
		t.Fatal(err)
	}
}

func (f *cutOffFixture) reservedCopies(t *testing.T, projectID string) int {
	t.Helper()
	var copies int
	if err := f.raw.QueryRow(`SELECT reserved_copies FROM database_instances WHERE project_id = $1`, projectID).Scan(&copies); err != nil {
		t.Fatal(err)
	}
	return copies
}

func (f *cutOffFixture) failedProject(t *testing.T) string {
	t.Helper()
	f.mock.CRDError = errors.New("cluster rejected")
	failed, err := f.svc.Provision(context.Background(), newProjectRequest())
	f.mock.CRDError = nil
	if err != nil || failed.Status != rowFailed {
		t.Fatalf("setup: the create should have failed: %+v %v", failed, err)
	}
	return failed.ProjectID
}

func TestAnAddCutOffAsItStartsHoldsNoPlanRoom(t *testing.T) {
	f := newCutOffFixture(t)
	created := createWithoutDatabase(t, f.svc)
	f.exec(t, cutAtBuildStart)

	if _, err := f.svc.AddDatabase(context.Background(), created.ProjectID, addPostgres()); err == nil {
		t.Fatal("the add went through a cut")
	}

	row, _ := f.pg.FindByProjectID(created.ProjectID)
	if row.Status != rowActive || !row.NoDatabase {
		t.Fatalf("row status=%s noDatabase=%v, want the project as it was", row.Status, row.NoDatabase)
	}
	if held := f.reservedCopies(t, created.ProjectID); held != 0 {
		t.Fatalf("a project with no database holds %d copies of plan room, want none", held)
	}
}

func TestARetryCutOffAsItStartsLeavesTheProjectFailed(t *testing.T) {
	f := newCutOffFixture(t)
	projectID := f.failedProject(t)
	f.exec(t, cutAtBuildStart)

	if _, err := f.svc.RetryFailedProject(context.Background(), projectID, testUser1, ""); err == nil {
		t.Fatal("the retry went through a cut")
	}

	row, _ := f.pg.FindByProjectID(projectID)
	if row.Status != rowFailed || row.NoDatabase || row.FailureReason == "" {
		t.Fatalf("row status=%s noDatabase=%v reason=%q, want the failed project", row.Status, row.NoDatabase, row.FailureReason)
	}
	if slots, _ := f.pg.CountOrgProjects("org1"); slots != 0 {
		t.Fatalf("a failed project holds %d project slots, want none", slots)
	}

	// What the cut run left of its namespace is the rollback sweep's, and the retry then works.
	f.exec(t, `DROP TRIGGER cut_off_writes ON database_instances`)
	f.svc.RetryFailedRollbacks(context.Background())
	*f.now = f.now.Add(RetryAttemptWindow)
	resp, err := f.svc.RetryFailedProject(context.Background(), projectID, testUser1, "")
	if err != nil || resp.Status != rowActive || resp.NoDatabase {
		t.Fatalf("the retry made again: %+v %v", resp, err)
	}
}
