//go:build integration

package service

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// EXC-1172: the write that makes a built project ACTIVE can be reported as failed although it was made. The
// build must find out before it removes anything.

var errConnectionLost = errors.New("connection reset by peer")

// lostActivation is the platform store as one build sees it when its ACTIVE write is reported as failed.
type lostActivation struct {
	*postgres.Store
	landed     bool // the write reached the database; only the reply was lost
	unreadable bool // and nothing can be read or written afterwards
	settled    bool // or a recovery pass settled the add meanwhile: ACTIVE, without the database
	lost       bool
}

func (s *lostActivation) UpdateIfStatus(inst *domain.DatabaseInstance, expected string) error {
	if s.lost || inst.Status != string(domain.StatusActive) {
		return s.Store.UpdateIfStatus(inst, expected)
	}
	s.lost = true
	if s.landed {
		if err := s.Store.UpdateIfStatus(inst, expected); err != nil {
			return err
		}
	}
	return errConnectionLost
}

// Update is the ACTIVE write of a project without a database.
func (s *lostActivation) Update(inst *domain.DatabaseInstance) error {
	if s.lost || inst.Status != string(domain.StatusActive) {
		return s.Store.Update(inst)
	}
	s.lost = true
	if s.landed {
		if err := s.Store.Update(inst); err != nil {
			return err
		}
	}
	return errConnectionLost
}

// ActivateAddedDatabase is the ACTIVE write of a database added to a project created without one.
func (s *lostActivation) ActivateAddedDatabase(inst *domain.DatabaseInstance, expected string) error {
	if s.lost {
		return s.Store.ActivateAddedDatabase(inst, expected)
	}
	s.lost = true
	if s.settled {
		bare := inst.Clone()
		bare.NoDatabase = true
		if err := s.Store.UpdateIfStatus(bare, expected); err != nil {
			return err
		}
	}
	if s.landed {
		if err := s.Store.ActivateAddedDatabase(inst, expected); err != nil {
			return err
		}
	}
	return errConnectionLost
}

func (s *lostActivation) FindByProjectID(projectID string) (*domain.DatabaseInstance, error) {
	if s.lost && s.unreadable {
		return nil, errConnectionLost
	}
	return s.Store.FindByProjectID(projectID)
}

func (s *lostActivation) RecordRollbackRetry(projectID, rollbackLog, failureReason, expected string) error {
	if s.lost && s.unreadable {
		return errConnectionLost
	}
	return s.Store.RecordRollbackRetry(projectID, rollbackLog, failureReason, expected)
}

func (f *cutOffFixture) createLosingTheActivation(t *testing.T, store *lostActivation) (*domain.ProvisioningResponse, *domain.DatabaseInstance, error) {
	t.Helper()
	store.Store = f.pg
	f.svc.store = store
	resp, err := f.svc.Provision(context.Background(), newProjectRequest())
	f.svc.store = f.pg
	if !store.lost {
		t.Fatalf("setup: the build never reached its ACTIVE write: %+v %v", resp, err)
	}
	rows, listErr := f.pg.FindAll()
	if listErr != nil || len(rows) != 1 {
		t.Fatalf("setup: %d rows, %v", len(rows), listErr)
	}
	return resp, rows[0], err
}

func TestACreateWhoseActiveWriteLandedIsKept(t *testing.T) {
	f := newCutOffFixture(t)

	resp, row, err := f.createLosingTheActivation(t, &lostActivation{landed: true})

	if err != nil || resp.Status != rowActive {
		t.Fatalf("create: %+v %v, want ACTIVE", resp, err)
	}
	if row.Status != rowActive || !f.mock.Namespaces[row.Namespace] {
		t.Fatalf("row %s, namespace kept=%v; want an ACTIVE project that still has its database", row.Status, f.mock.Namespaces[row.Namespace])
	}
}

// The control of the one above: the same error with no write behind it is an ordinary failure.
func TestACreateWhoseActiveWriteNeverLandedIsRolledBack(t *testing.T) {
	f := newCutOffFixture(t)

	resp, row, err := f.createLosingTheActivation(t, &lostActivation{})

	if err != nil || resp.Status != rowFailed {
		t.Fatalf("create: %+v %v, want FAILED", resp, err)
	}
	if row.Status != rowFailed || f.mock.Namespaces[row.Namespace] {
		t.Fatalf("row %s, namespace left=%v; want FAILED and removed", row.Status, f.mock.Namespaces[row.Namespace])
	}
}

func TestACreateThatCannotReadItsRowBackRemovesNothing(t *testing.T) {
	for name, landed := range map[string]bool{"the write landed": true, "it did not": false} {
		t.Run(name, func(t *testing.T) {
			f := newCutOffFixture(t)

			_, row, err := f.createLosingTheActivation(t, &lostActivation{landed: landed, unreadable: true})

			if !errors.Is(err, errConnectionLost) {
				t.Fatalf("err = %v, want the unknown outcome reported", err)
			}
			if !f.mock.Namespaces[row.Namespace] {
				t.Fatal("the database was removed without knowing what the row says")
			}
			// The recovery pass decides once the store answers: it keeps an ACTIVE project and settles one
			// still being built, whose lease the ended build gave back.
			f.svc.RecoverInterruptedCreates(context.Background())
			after, _ := f.pg.FindByProjectID(row.ProjectID)
			want := rowFailed
			if landed {
				want = rowActive
			}
			if after.Status != want || f.mock.Namespaces[row.Namespace] != landed {
				t.Fatalf("after recovery: %s, namespace=%v; want %s", after.Status, f.mock.Namespaces[row.Namespace], want)
			}
		})
	}
}

// pendingActivation reports the ACTIVE write as failed while the database has not yet finished making it, as a
// commit waiting on its standbys does once the caller has given up.
type pendingActivation struct {
	*postgres.Store
	raw       *sql.DB
	lost      bool
	committed chan error
}

func (s *pendingActivation) UpdateIfStatus(inst *domain.DatabaseInstance, expected string) error {
	if s.lost || inst.Status != string(domain.StatusActive) {
		return s.Store.UpdateIfStatus(inst, expected)
	}
	s.lost = true
	tx, err := s.raw.Begin()
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE database_instances SET status = 'ACTIVE' WHERE project_id = $1`, inst.ProjectID); err != nil {
		return err
	}
	go func() {
		time.Sleep(500 * time.Millisecond)
		s.committed <- tx.Commit()
	}()
	return errConnectionLost
}

// A read alone would still see PROVISIONING here; the build has to wait for the write before it decides.
func TestACreateWaitsForAnActiveWriteStillInFlight(t *testing.T) {
	f := newCutOffFixture(t)
	store := &pendingActivation{Store: f.pg, raw: f.raw, committed: make(chan error, 1)}
	f.svc.store = store

	resp, err := f.svc.Provision(context.Background(), newProjectRequest())

	if !store.lost {
		t.Fatalf("setup: the build never reached its ACTIVE write: %+v %v", resp, err)
	}
	if commitErr := <-store.committed; commitErr != nil {
		t.Fatalf("setup: commit: %v", commitErr)
	}
	if err != nil || resp.Status != rowActive || !f.mock.Namespaces[resp.Namespace] {
		t.Fatalf("create: %+v %v, want ACTIVE with its database", resp, err)
	}
}

// A project without a database has its own ACTIVE write, and its namespace is what would be removed.
func TestACreateWithoutADatabaseWhoseActiveWriteReportsAnError(t *testing.T) {
	cases := map[string]struct {
		store      lostActivation
		wantStatus string
		wantErr    bool
	}{
		"the write landed":                      {lostActivation{landed: true}, rowActive, false},
		"it did not":                            {lostActivation{}, rowFailed, false},
		"it landed and the row cannot be read":  {lostActivation{landed: true, unreadable: true}, rowActive, true},
		"it did not and the row cannot be read": {lostActivation{unreadable: true}, string(domain.StatusProvisioning), true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newCutOffFixture(t)
			store := tc.store
			store.Store = f.pg
			f.svc.store = &store

			_, err := f.svc.Provision(context.Background(), domain.ProvisioningRequest{
				ProjectName: "apps only", OrgID: "org1", OwnerID: testUser1, NoDatabase: true,
			})

			rows, _ := f.pg.FindAll()
			if !store.lost || len(rows) != 1 || (err != nil) != tc.wantErr {
				t.Fatalf("lost=%v rows=%d err=%v", store.lost, len(rows), err)
			}
			keeps := tc.wantStatus != rowFailed
			if rows[0].Status != tc.wantStatus || f.mock.Namespaces[rows[0].Namespace] != keeps {
				t.Fatalf("row %s, namespace=%v; want %s, namespace=%v",
					rows[0].Status, f.mock.Namespaces[rows[0].Namespace], tc.wantStatus, keeps)
			}
		})
	}
}

func TestAnAddWhoseActiveWriteReportsAnError(t *testing.T) {
	cases := map[string]struct {
		store       lostActivation
		wantErr     bool
		wantCluster bool // the added database is still there when the add ends
		wantAdded   bool // the project has its database once recovery has looked
	}{
		"the write landed":                      {lostActivation{landed: true}, false, true, true},
		"a recovery pass settled it first":      {lostActivation{settled: true}, false, false, false},
		"it did not":                            {lostActivation{}, false, false, false},
		"it landed and the row cannot be read":  {lostActivation{landed: true, unreadable: true}, true, true, true},
		"it did not and the row cannot be read": {lostActivation{unreadable: true}, true, true, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newCutOffFixture(t)
			created := createWithoutDatabase(t, f.svc)
			store := tc.store
			store.Store = f.pg
			f.svc.store = &store

			resp, err := f.svc.AddDatabase(context.Background(), created.ProjectID, addPostgres())

			f.svc.store = f.pg
			cluster := created.Namespace + "/" + created.ProjectID + "-postgres"
			_, kept := f.mock.CRDs[cluster]
			if !store.lost || (err != nil) != tc.wantErr || kept != tc.wantCluster {
				t.Fatalf("lost=%v err=%v cluster kept=%v, want %v", store.lost, err, kept, tc.wantCluster)
			}
			if tc.store.landed && !tc.wantErr && (resp.Status != rowActive || resp.NoDatabase) {
				t.Fatalf("response %+v, want ACTIVE with its database", resp)
			}
			f.svc.RecoverInterruptedDatabaseAdds(context.Background())
			row, _ := f.pg.FindByProjectID(created.ProjectID)
			_, kept = f.mock.CRDs[cluster]
			if row.Status != rowActive || row.NoDatabase == tc.wantAdded || kept != tc.wantAdded {
				t.Fatalf("after recovery: %s noDatabase=%v cluster=%v, want added=%v", row.Status, row.NoDatabase, kept, tc.wantAdded)
			}
		})
	}
}
