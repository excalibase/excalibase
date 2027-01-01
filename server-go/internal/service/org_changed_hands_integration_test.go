//go:build integration

package service

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

type recordingStep struct {
	mu   sync.Mutex
	open bool
	on   func()
}

func (s *recordingStep) set(open bool) { s.mu.Lock(); defer s.mu.Unlock(); s.open = open }
func (s *recordingStep) isOpen() bool  { s.mu.Lock(); defer s.mu.Unlock(); return s.open }

func (*recordingStep) Name() string { return "port" }
func (s *recordingStep) Stop(context.Context, string) error {
	if f := s.on; f != nil {
		s.on = nil
		f()
	}
	s.set(false)
	return nil
}
func (s *recordingStep) Restore(context.Context, string) error { s.set(true); return nil }

// changedHands is an organisation with a new owner, seen once the regular pass has run. afterwards runs before that.
func changedHands(t *testing.T, afterwards func(*adminconsole.SuspensionService)) *recordingStep {
	t.Helper()
	ctx := context.Background()
	lab := newCancelledAccountLab(t)
	pg := lab.pg
	for _, q := range []string{`DELETE FROM account_deletions`, `UPDATE users SET active = true`} {
		if _, err := pg.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := pg.CreateUser(ctx, &domain.User{ID: "usr-bob", Username: "usr-bob", Email: "b@example.test", PasswordHash: "x", Role: "user", Active: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.DB().Exec(`INSERT INTO org_members (org_id, user_id, role) VALUES ('org1','usr-bob','owner')`); err != nil {
		t.Fatal(err)
	}
	console := postgres.NewAdminConsole(pg.DB())
	svc := adminconsole.NewSuspensionService(console, nil, pg)
	step := &recordingStep{open: true}
	var moveErr error
	var gen int64
	if err := pg.DB().QueryRow(`SELECT credential_generation FROM users WHERE id='usr-alice'`).Scan(&gen); err != nil {
		t.Fatal(err)
	}
	ctx = credgen.With(ctx, "usr-alice", gen)
	step.on = func() {
		_, moveErr = lab.acct.TransferOwnership(ctx, "org1", "usr-alice", "usr-bob")
	}
	svc.AddServingSteps(step)
	if _, err := svc.Suspend(ctx, adminconsole.Actor{ID: "staff"}, "usr-alice", adminconsole.Reason{Text: "test", Code: "other"}); err != nil {
		t.Fatal(err)
	}
	if moveErr != nil {
		t.Fatalf("the transfer: %v", moveErr)
	}
	if afterwards != nil {
		afterwards(svc)
	}
	if _, err := svc.Unsuspend(context.Background(), adminconsole.Actor{ID: "staff"}, "usr-alice", "test"); err != nil {
		t.Fatal(err)
	}
	// The regular pass of any server, once its quiet time is over.
	if _, err := pg.DB().Exec(`UPDATE due_work SET due_at = now() - interval '1 second', wake_due = NULL`); err != nil {
		t.Fatal(err)
	}
	svc.UseQueue(pg, "test")
	for i := 0; i < 50 && !step.isOpen(); i++ {
		svc.FinishUnsettled(ctx)
		time.Sleep(50 * time.Millisecond)
	}
	return step
}

// A project's ports open again after its organisation changed hands.
func TestAnOrganisationThatChangedHandsOpensItsPorts(t *testing.T) {
	if !changedHands(t, nil).isOpen() {
		t.Fatal("the port is still closed after the release, and the new owner is not suspended")
	}
}

func TestAnOrganisationGivenToASuspendedOwnerStaysClosed(t *testing.T) {
	step := changedHands(t, func(svc *adminconsole.SuspensionService) {
		if _, err := svc.Suspend(context.Background(), adminconsole.Actor{ID: "staff"}, "usr-bob", adminconsole.Reason{Text: "test", Code: "other"}); err != nil {
			t.Fatal(err)
		}
	})
	if step.isOpen() {
		t.Fatal("the port is open while the new owner is suspended")
	}
}
