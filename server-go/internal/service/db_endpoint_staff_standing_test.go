package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
)

// staff is a platform admin, who may work on a suspended account's project.
func staff() context.Context { return orgguard.WithPlatformOverride(context.Background()) }

// EXC-1564: what a platform admin changes at a closed port is kept for the release and opens nothing, whether the
// organisation's owner was suspended before the change or in the middle of it.
func TestAnAdminsChangeKeepsAClosedPortClosed(t *testing.T) {
	for _, dbType := range []domain.DatabaseType{domain.PostgreSQL, domain.MySQL} {
		for name, change := range portChanges {
			t.Run(string(dbType)+" "+name+", closed before", func(t *testing.T) {
				h := newBlockedHarness(t, dbType)
				h.stop(t)
				h.kube.during = func() { t.Error("a public Service was written") }
				h.adminKeepsClosed(t, change)
			})
			t.Run(string(dbType)+" "+name+", closed meanwhile", func(t *testing.T) {
				h := newBlockedHarness(t, dbType)
				h.kube.during = func() { h.stop(t) }
				h.adminKeepsClosed(t, change)
			})
		}
	}
}

func (h *standingHarness) adminKeepsClosed(t *testing.T, change portChange) {
	t.Helper()
	err := change.run(staff(), t, h)
	h.kube.during = nil
	h.closed(t, "after the change")
	if err != nil && !errors.Is(err, orgguard.ErrOrgSuspended) {
		t.Fatalf("the change: %v", err)
	}
	if err != nil { // told that the account was suspended meanwhile: the same change again is kept
		if err := change.run(staff(), t, h); err != nil {
			t.Fatalf("the change again: %v", err)
		}
		h.closed(t, "after the change again")
	}
	h.release(t)
	h.carries(t, change.ranges, change.deny)
}

func TestAnAdminCannotOpenAClosedPort(t *testing.T) {
	h := newStandingHarness(t, domain.PostgreSQL)
	reader := h.reader(t)
	h.stop(t)
	h.kube.during = func() { t.Error("a public Service was written") }
	if _, err := reader.SetPublic(staff(), h.inst.ProjectID, true); !errors.Is(err, orgguard.ErrOrgSuspended) {
		t.Errorf("the public port: %v", err)
	}
	if _, err := reader.SetReadAddress(staff(), h.inst.ProjectID, true); !errors.Is(err, orgguard.ErrOrgSuspended) {
		t.Errorf("the read port: %v", err)
	}
	if err := reader.FollowCopies(staff(), h.inst, 3); err != nil {
		t.Errorf("more copies: %v", err)
	}
	h.closed(t, "after the three")
	h.kube.during = nil
	h.release(t)
	h.carries(t, nil, false)
}

// resumes starts the project's paused database as a platform admin.
func (h *standingHarness) resumes(t *testing.T) {
	t.Helper()
	svc, store, _, _ := setupPauseTest(t)
	svc.endpoints = h.republish
	paused := *h.inst
	paused.Status, paused.PauseReason = string(domain.StatusPaused), domain.PauseReasonIdle7Days
	store.Create(&paused)
	if err := svc.Resume(staff(), paused.ProjectID); err != nil {
		t.Errorf("the resume: %v", err)
	}
	if inst, err := store.FindByProjectID(paused.ProjectID); err != nil || inst.Status != string(domain.StatusActive) {
		t.Errorf("the project is %+v, %v", inst, err)
	}
}

// A platform admin may start a suspended account's database: it runs, and its port waits for the release.
func TestAnAdminsResumeLeavesAClosedPortClosed(t *testing.T) {
	h := newStandingHarness(t, domain.PostgreSQL)
	h.stop(t)
	h.resumes(t)
	h.closed(t, "after the resume")
	h.release(t)
	h.carries(t, nil, false)
}

// The mirror, for a platform admin: a suspended maker in an organisation whose owner is in good standing keeps no port
// closed, so each of the admin's acts ends with both ports open.
func TestAnAdminsActLeavesThePortOfASuspendedMakerOpen(t *testing.T) {
	for name, change := range portChanges {
		t.Run(name, func(t *testing.T) {
			h := newBlockedHarness(t, domain.PostgreSQL)
			h.makerGone = true
			if err := change.run(staff(), t, h); err != nil {
				t.Errorf("the change: %v", err)
			}
			h.carries(t, change.ranges, change.deny)
		})
	}
	t.Run("opening, copies and resume", func(t *testing.T) {
		h := newStandingHarness(t, domain.PostgreSQL)
		h.makerGone = true
		reader := h.reader(t)
		for _, open := range []bool{false, true} {
			if _, err := reader.SetPublic(staff(), h.inst.ProjectID, open); err != nil {
				t.Errorf("the public port, open %v: %v", open, err)
			}
		}
		if _, err := reader.SetReadAddress(staff(), h.inst.ProjectID, true); err != nil {
			t.Errorf("the read port: %v", err)
		}
		if err := errors.Join(reader.FollowCopies(staff(), h.inst, 1), reader.FollowCopies(staff(), h.inst, 3)); err != nil {
			t.Errorf("fewer and more copies: %v", err)
		}
		h.carries(t, nil, false)
		if err := reader.Withdraw(context.Background(), h.inst); err != nil {
			t.Fatal(err)
		}
		h.resumes(t)
		h.carries(t, nil, false)
	})
}
