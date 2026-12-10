package sshtunnel

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
)

func (r *rig) recheck(t *testing.T, ids ...string) []string {
	t.Helper()
	closeIDs, err := r.svc.Recheck(context.Background(), ids)
	if err != nil {
		t.Fatal(err)
	}
	return closeIDs
}

func TestRecheck_AStillAllowedSessionStaysOpenAndIsMarkedChecked(t *testing.T) {
	r := newRig(t, roomy())
	opened := r.open(keyX, projectP)
	if closeIDs := r.recheck(t, opened.SessionID); len(closeIDs) != 0 {
		t.Fatalf("closed %v", closeIDs)
	}
	if !slices.Equal(r.store.checked, []string{opened.SessionID}) {
		t.Fatalf("checked %v", r.store.checked)
	}
}

// Each recheck asks again, from the stored target, never from a remembered answer.
func TestRecheck_DecidesAgainFromTheStoredTarget(t *testing.T) {
	r := newRig(t, roomy())
	opened := r.open(keyX, projectP)
	before := r.decider.calls()
	r.recheck(t, opened.SessionID)
	r.recheck(t, opened.SessionID)
	if r.decider.calls() != before+2 {
		t.Fatalf("decisions %d, want %d", r.decider.calls(), before+2)
	}
	r.decider.mu.Lock()
	last := r.decider.asked[len(r.decider.asked)-1]
	r.decider.mu.Unlock()
	want := service.SSHAuthorizeRequest{KeyID: keyX, Host: projectP, Port: domain.SSHPortPostgres, ClientIP: clientAddr}
	if last != want {
		t.Fatalf("asked %+v, want %+v", last, want)
	}
}

func TestRecheck_ASessionNoLongerAllowedIsClosedWithTheReason(t *testing.T) {
	r := newRig(t, roomy())
	kept := r.open(keyY, projectP)
	lost := r.open(keyX, projectP)
	r.decider.refuseFrom(keyX, projectP, domain.SSHDenyForbidden)
	closeIDs := r.recheck(t, kept.SessionID, lost.SessionID)
	if !slices.Equal(closeIDs, []string{lost.SessionID}) {
		t.Fatalf("closed %v", closeIDs)
	}
	if got := r.store.closes[lost.SessionID]; got.Reason != "recheck:forbidden" {
		t.Fatalf("close %+v", got)
	}
	if keptClose, closed := r.store.closes[kept.SessionID]; closed {
		t.Fatalf("the allowed session was closed: %+v", keptClose)
	}
}

func TestRecheck_UnknownAndClosedSessionsAreClosed(t *testing.T) {
	r := newRig(t, roomy())
	opened := r.open(keyX, projectP)
	if err := r.store.CloseSessions(context.Background(), []Close{{SessionID: opened.SessionID, Reason: "client"}}); err != nil {
		t.Fatal(err)
	}
	unknown, err := NewSessionID()
	if err != nil {
		t.Fatal(err)
	}
	closeIDs := r.recheck(t, opened.SessionID, unknown)
	slices.Sort(closeIDs)
	want := []string{opened.SessionID, unknown}
	slices.Sort(want)
	if !slices.Equal(closeIDs, want) {
		t.Fatalf("closed %v, want %v", closeIDs, want)
	}
}

// An allow that names another user or project than the session's is not this session's allow.
func TestRecheck_AnAllowForSomeoneElseCloses(t *testing.T) {
	r := newRig(t, roomy())
	opened := r.open(keyX, projectP)
	r.decider.mu.Lock()
	r.decider.owners[keyX] = userY
	r.decider.mu.Unlock()
	if closeIDs := r.recheck(t, opened.SessionID); !slices.Equal(closeIDs, []string{opened.SessionID}) {
		t.Fatalf("closed %v", closeIDs)
	}
}

// A recheck spends no open budget: it is not an open.
func TestRecheck_SpendsNoOpenBudget(t *testing.T) {
	cfg := roomy()
	cfg.Limits.PerUser = 1
	r := newRig(t, cfg)
	opened := r.open(keyX, projectP)
	for range 3 {
		if closeIDs := r.recheck(t, opened.SessionID); len(closeIDs) != 0 {
			t.Fatalf("closed %v", closeIDs)
		}
	}
}

func TestRecheck_RefusesMalformedOrTooManyIDs(t *testing.T) {
	cfg := roomy()
	cfg.MaxRecheck = 2
	r := newRig(t, cfg)
	good, _ := NewSessionID()
	for name, ids := range map[string][]string{
		"malformed": {"sshs_nothex"},
		"too many":  {good, good, good},
		"long":      {strings.Repeat("a", 5000)},
	} {
		if _, err := r.svc.Recheck(context.Background(), ids); !errors.Is(err, ErrBadRecheck) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A store that cannot be read is an error, so the bastion counts a missed recheck.
func TestRecheck_AStoreThatCannotBeReadIsAnError(t *testing.T) {
	r := newRig(t, roomy())
	opened := r.open(keyX, projectP)
	r.store.failRead = true
	if _, err := r.svc.Recheck(context.Background(), []string{opened.SessionID}); err == nil {
		t.Fatal("no error")
	}
}

// A fact read that fails is no answer: the session is neither closed nor marked
// checked, so a brief outage closes nothing and a long one ends in the bastion's
// missed-recheck rule and the sweeper's lost close.
func TestRecheck_AnUnavailableDecisionNeitherClosesNorMarks(t *testing.T) {
	r := newRig(t, roomy())
	kept := r.open(keyY, projectP)
	unsure := r.open(keyX, projectP)
	r.decider.refuseFrom(keyX, projectP, domain.SSHDenyUnavailable)
	if closeIDs := r.recheck(t, kept.SessionID, unsure.SessionID); len(closeIDs) != 0 {
		t.Fatalf("closed %v on an unavailable read", closeIDs)
	}
	if got, closed := r.store.closes[unsure.SessionID]; closed {
		t.Fatalf("recorded a close on an unavailable read: %+v", got)
	}
	if !slices.Equal(r.store.checked, []string{kept.SessionID}) {
		t.Fatalf("checked %v, want only the decided session", r.store.checked)
	}
}
