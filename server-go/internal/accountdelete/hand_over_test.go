package accountdelete

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const (
	testStaff = "staff-1"
	testTaker = "user-taker"
	testOrg   = "org-team"
)

var errAway = errors.New("the database is away")

// fakeHandOver is the store's side of a hand over, with what each step answers.
type fakeHandOver struct {
	choiceErr, heldErr, moveErr error
	held                        Held
	moved                       int
	// onHeld runs as the held projects are read; moveCtxErr is the state of the context the move got.
	onHeld     func()
	moveCtxErr error
}

func (f *fakeHandOver) HandOverChoice(context.Context, string, string) (*HandOverChoice, error) {
	if f.choiceErr != nil {
		return nil, f.choiceErr
	}
	return &HandOverChoice{OrgName: "Team", People: []HandOverTaker{{UserID: testTaker}, {UserID: testStaff}}}, nil
}

func (f *fakeHandOver) HeldProjects(context.Context, string, string) (*Held, error) {
	if f.onHeld != nil {
		f.onHeld()
	}
	held := f.held
	return &held, f.heldErr
}

func (f *fakeHandOver) HandOverStuck(ctx context.Context, _ *SchedulingClaim, _, orgID, _ string) (*Transfer, error) {
	f.moveCtxErr = ctx.Err()
	if f.moveErr != nil {
		return nil, f.moveErr
	}
	f.moved++
	return &Transfer{OrgID: orgID}, nil
}

// newStuckHarness is a deletion whose grace ended, with one project it scheduled and still records.
func newStuckHarness() (*harness, *fakeHandOver) {
	h := newHarness(Holdings{})
	h.store.pending = &Request{UserID: testUser, Now: testNow, DueAt: testNow.Add(-time.Hour)}
	h.projects.status[testProj] = string(domain.StatusPendingDeletion)
	over := &fakeHandOver{held: Held{Queued: []string{testProj}, Names: map[string]string{testProj: "billing"},
		RestoreDue: map[string]time.Time{testProj: *h.projects.due}}}
	h.svc.deps.HandOver = over
	return h, over
}

func handOver(h *harness) (*Transfer, error) {
	return h.svc.HandOverStuck(context.Background(), testStaff, testUser, testOrg, testTaker)
}

func requireLeaseBack(t *testing.T, h *harness) {
	t.Helper()
	if h.store.busy || h.store.releaseCalls == 0 {
		t.Fatalf("the lease was not given back: busy %v, releases %d", h.store.busy, h.store.releaseCalls)
	}
}

func TestHandOverStuck_BringsBackUnprotectedThenMoves(t *testing.T) {
	h, over := newStuckHarness()
	moved, err := handOver(h)
	if err != nil || moved == nil || moved.OrgID != testOrg || over.moved != 1 {
		t.Fatalf("moved %+v, %v", moved, err)
	}
	if !slices.Equal(h.projects.unprotected, []string{testProj}) {
		t.Fatalf("brought back unprotected %v", h.projects.unprotected)
	}
	requireLeaseBack(t, h)
	// The account goes right after, nothing else blocking it.
	if !h.store.purged {
		t.Fatal("the leaving account was not removed")
	}
}

func TestHandOverStuck_RefusedBeforeTheLease(t *testing.T) {
	cases := []struct {
		name  string
		to    string
		setup func(*harness, *fakeHandOver)
		want  error
	}{
		{"staff name themselves", testStaff, func(*harness, *fakeHandOver) {}, ErrHandOverToSelf},
		{"not stuck", testTaker, func(_ *harness, f *fakeHandOver) { f.choiceErr = ErrNotStuck }, ErrNotStuck},
		{"not one who can take it", "user-viewer", func(*harness, *fakeHandOver) {}, ErrTargetNotEligible},
		{"busy", testTaker, func(h *harness, _ *fakeHandOver) { h.store.busy = true }, ErrBusy},
	}
	for _, c := range cases {
		h, over := newStuckHarness()
		c.setup(h, over)
		_, err := h.svc.HandOverStuck(context.Background(), testStaff, testUser, testOrg, c.to)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
		if over.moved != 0 || len(h.projects.unprotected) != 0 || h.store.releaseCalls != 0 {
			t.Errorf("%s: moved %d, brought back %v, releases %d", c.name, over.moved, h.projects.unprotected, h.store.releaseCalls)
		}
	}
}

// claimFails is a database that goes away as the lease is asked for.
type claimFails struct{ *fakeStore }

func (claimFails) ClaimScheduling(context.Context, string) (*SchedulingClaim, error) {
	return nil, errAway
}

func TestHandOverStuck_WhatCannotBeReadOrWired(t *testing.T) {
	h, over := newStuckHarness()
	h.svc.deps.Store = claimFails{h.store}
	if _, err := handOver(h); !errors.Is(err, errAway) || over.moved != 0 {
		t.Fatalf("claim: %v, moved %d", err, over.moved)
	}
	h.svc.deps.HandOver = nil
	if _, err := handOver(h); err == nil {
		t.Fatal("handed over with no hand over store")
	}
	if _, err := h.svc.HandOverChoice(context.Background(), testUser, testOrg); err == nil {
		t.Fatal("listed with no hand over store")
	}
}

func TestHandOverStuck_EveryFailureGivesTheLeaseBackAndMovesNothing(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*harness, *fakeHandOver)
		want  []error
	}{
		{"held projects unreadable", func(_ *harness, f *fakeHandOver) { f.heldErr = errAway }, []error{errAway}},
		{"a restore fails", func(h *harness, _ *fakeHandOver) { h.projects.restoreErr = errAway }, []error{ErrProjectsNotBack, errAway}},
		{"a status cannot be read after a restore gave up", func(h *harness, _ *fakeHandOver) {
			h.svc.deps.Projects = &statusGoesAway{fakeProjects: h.projects}
		}, []error{errAway}},
		{"the move is refused", func(_ *harness, f *fakeHandOver) { f.moveErr = ErrTargetNotEligible }, []error{ErrTargetNotEligible}},
	}
	for _, c := range cases {
		h, over := newStuckHarness()
		c.setup(h, over)
		moved, err := handOver(h)
		for _, want := range c.want {
			if !errors.Is(err, want) {
				t.Errorf("%s: %v, want %v", c.name, err, want)
			}
		}
		if moved != nil || over.moved != 0 || h.store.purged {
			t.Errorf("%s: moved %+v, purged %v", c.name, moved, h.store.purged)
		}
		requireLeaseBack(t, h)
	}
}

func TestHandOverStuck_NamesTheProjectThatDoesNotComeBack(t *testing.T) {
	h, _ := newStuckHarness()
	h.projects.restoreErr = &PlanFullError{Reason: "Your plan allows 1 project"}
	_, err := handOver(h)
	var notBack *ProjectNotBackError
	var full *PlanFullError
	if !errors.As(err, &notBack) || notBack.Project != "billing" || !errors.As(err, &full) || errors.Is(err, ErrProjectsNotBack) {
		t.Fatalf("a full plan: %v", err)
	}
	if err.Error() != "project billing: Your plan allows 1 project" {
		t.Fatalf("says %q", err.Error())
	}
}

// statusGoesAway answers that the project is gone once, then the database is away.
type statusGoesAway struct {
	*fakeProjects
	reads int
}

func (p *statusGoesAway) ProjectStatus(context.Context, string) (string, error) {
	p.reads++
	if p.reads > 1 {
		return "", errAway
	}
	return "", nil
}

// A project that is gone or already being deleted cannot be brought back and does not hold the hand over.
func TestHandOverStuck_LeavesAProjectThatIsGoneOrBeingDeleted(t *testing.T) {
	for _, status := range []string{"", string(domain.StatusDeleting)} {
		h, over := newStuckHarness()
		h.projects.status[testProj] = status
		if _, err := handOver(h); err != nil || over.moved != 1 || len(h.projects.unprotected) != 0 {
			t.Fatalf("status %q: %v, moved %d, brought back %v", status, err, over.moved, h.projects.unprotected)
		}
	}
}

// Scheduled under another date than the recorded one: the restore leaves it, the hand over takes it back all the same.
func TestHandOverStuck_TakesBackAProjectWithAnotherDateOnRecord(t *testing.T) {
	h, over := newStuckHarness()
	over.held.RestoreDue[testProj] = h.projects.due.Add(-time.Hour)
	if _, err := handOver(h); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(h.projects.unprotected, []string{testProj}) || over.moved != 1 {
		t.Fatalf("brought back %v, moved %d", h.projects.unprotected, over.moved)
	}
}

func TestHandOverStuck_GoesOnWhenTheRequestGoesAway(t *testing.T) {
	h, over := newStuckHarness()
	ctx, cancel := context.WithCancel(context.Background())
	over.onHeld = cancel
	if _, err := h.svc.HandOverStuck(ctx, testStaff, testUser, testOrg, testTaker); err != nil || over.moveCtxErr != nil {
		t.Fatalf("%v, the move saw %v", err, over.moveCtxErr)
	}
}

func TestHandOverStuck_ALeaseThatCannotBeEndedDoesNotUndoTheMove(t *testing.T) {
	h, _ := newStuckHarness()
	h.svc.SetRetryWait(time.Millisecond)
	h.store.releaseFailures = -1
	moved, err := handOver(h)
	if err != nil || moved == nil || h.store.releaseCalls != releaseAttempts {
		t.Fatalf("%+v %v after %d releases", moved, err, h.store.releaseCalls)
	}
}

// A project the deletion is still stopping is taken back with protection off too.
func TestHandOverStuck_TakesBackAProjectStillStopping(t *testing.T) {
	h, _ := newStuckHarness()
	h.projects.status[testProj] = string(domain.StatusPaused)
	asked := testNow.Add(time.Minute)
	h.projects.scheduledAt = &asked
	if _, err := handOver(h); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(h.projects.unprotected, []string{testProj}) {
		t.Fatalf("brought back unprotected %v", h.projects.unprotected)
	}
}
