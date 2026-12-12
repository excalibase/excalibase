package sshtunnel

import (
	"context"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// pushRig has three open tunnels: X and Y on project P, Y on project Q.
type pushRig struct {
	*rig
	xOnP, yOnP, yOnQ string
}

func newPushRig(t *testing.T) *pushRig {
	t.Helper()
	r := newRig(t, roomy())
	r.store.owners = map[string]string{projectP: userY, projectQ: userX}
	return &pushRig{rig: r, xOnP: r.open(keyX, projectP).SessionID, yOnP: r.open(keyY, projectP).SessionID, yOnQ: r.open(keyY, projectQ).SessionID}
}

func (p *pushRig) push(t *testing.T, trigger Trigger) []string {
	t.Helper()
	ids, err := p.svc.Push(context.Background(), trigger.Scope(), string(trigger.Kind))
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(ids)
	return ids
}

func (p *pushRig) refuseEveryoneOn(projectID string, reason domain.SSHDenyReason) {
	for _, key := range []string{keyX, keyX2, keyY} {
		p.decider.refuseFrom(key, projectID, reason)
	}
}

func (p *pushRig) wantClosed(t *testing.T, got []string, want ...string) {
	t.Helper()
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("closed %v, want %v", got, want)
	}
	for _, id := range want {
		if !p.store.sessions[id].Closed {
			t.Errorf("%s is not closed in the store", id)
		}
	}
	if len(p.store.closes) != len(want) {
		t.Errorf("the store closed %d sessions, want %d", len(p.store.closes), len(want))
	}
}

// One test per trigger of plan 3.3: the change closes the tunnels it took away and nobody else's.

func TestPush_AKeyRevokeClosesThatKeysTunnels(t *testing.T) {
	p := newPushRig(t)
	p.decider.refuseFrom(keyX, projectP, domain.SSHDenyForbidden)
	p.wantClosed(t, p.push(t, Trigger{Kind: KindKeyRevoked, Subject: keyX}), p.xOnP)
}

func TestPush_ARemovedMemberLosesTheirTunnels(t *testing.T) {
	p := newPushRig(t)
	p.decider.refuseFrom(keyX, projectP, domain.SSHDenyForbidden)
	p.wantClosed(t, p.push(t, Trigger{Kind: KindMemberRemoved, Subject: userX}), p.xOnP)
}

func TestPush_ARoleDropClosesTunnelsOnlyWhenTheRoleNoLongerAllows(t *testing.T) {
	p := newPushRig(t)
	if got := p.push(t, Trigger{Kind: KindRoleChanged, Subject: userY}); len(got) != 0 {
		t.Fatalf("a role that still allows closed %v", got)
	}
	p.decider.refuseFrom(keyY, projectP, domain.SSHDenyForbidden)
	p.wantClosed(t, p.push(t, Trigger{Kind: KindRoleChanged, Subject: userY}), p.yOnP)
}

func TestPush_AUserSuspensionClosesEveryTunnelOfThatUser(t *testing.T) {
	p := newPushRig(t)
	p.decider.refuseFrom(keyY, projectP, domain.SSHDenyForbidden)
	p.decider.refuseFrom(keyY, projectQ, domain.SSHDenyForbidden)
	p.wantClosed(t, p.push(t, Trigger{Kind: KindUserSuspended, Subject: userY}), p.yOnP, p.yOnQ)
}

func TestPush_AnOrgSuspensionClosesTheTunnelsOfEveryMemberOnItsProjects(t *testing.T) {
	p := newPushRig(t)
	p.refuseEveryoneOn(projectP, domain.SSHDenyForbidden)
	p.wantClosed(t, p.push(t, Trigger{Kind: KindOrgSuspended, Subject: userY}), p.xOnP, p.yOnP)
}

func TestPush_TurningTheProjectSwitchOffClosesThatProjectsTunnels(t *testing.T) {
	p := newPushRig(t)
	p.refuseEveryoneOn(projectP, domain.SSHDenySwitchOff)
	p.wantClosed(t, p.push(t, Trigger{Kind: KindSwitchChanged, Subject: projectP}), p.xOnP, p.yOnP)
}

func TestPush_AnAllowListChangeClosesOnlyTheTunnelsItNowRefuses(t *testing.T) {
	p := newPushRig(t)
	p.decider.refuseFrom(keyX, projectP, domain.SSHDenyBanned)
	p.wantClosed(t, p.push(t, Trigger{Kind: KindAllowListChanged, Subject: projectP}), p.xOnP)
}

func TestPush_ANewBanOnTheClientsAddressClosesItsTunnels(t *testing.T) {
	p := newPushRig(t)
	p.decider.refuseFrom(keyX, projectP, domain.SSHDenyBanned)
	p.wantClosed(t, p.push(t, Trigger{Kind: KindBanChanged, Subject: projectP}), p.xOnP)
}

func TestPush_APausedOrDeletedProjectClosesItsTunnels(t *testing.T) {
	p := newPushRig(t)
	p.refuseEveryoneOn(projectQ, domain.SSHDenyProjectNotRunning)
	p.wantClosed(t, p.push(t, Trigger{Kind: KindProjectChanged, Subject: projectQ}), p.yOnQ)
}

// A trigger is a hint to look again, not a verdict: nothing refused now stays open, nothing allowed closes.
func TestPush_ATriggerThatChangesNothingClosesNothing(t *testing.T) {
	p := newPushRig(t)
	for _, kind := range []TriggerKind{KindKeyRevoked, KindMemberRemoved, KindUserSuspended} {
		if got := p.push(t, Trigger{Kind: kind, Subject: keyX}); len(got) != 0 {
			t.Errorf("%s closed %v", kind, got)
		}
	}
	if len(p.store.closes) != 0 {
		t.Fatalf("closes %v", p.store.closes)
	}
	if len(p.store.checked) == 0 {
		t.Fatal("the sessions it looked at were not marked checked")
	}
}

func TestPush_ASessionWhoseFactsCannotBeReadIsKept(t *testing.T) {
	p := newPushRig(t)
	p.decider.refuseFrom(keyX, projectP, domain.SSHDenyUnavailable)
	if got := p.push(t, Trigger{Kind: KindKeyRevoked, Subject: keyX}); len(got) != 0 {
		t.Fatalf("closed %v on an unreadable answer", got)
	}
}

func TestPush_AStoreThatCannotBeReadIsAnErrorTheCallerCanCount(t *testing.T) {
	p := newPushRig(t)
	p.store.failRead = true
	if _, err := p.svc.Push(context.Background(), Scope{KeyID: keyX}, "test"); err == nil {
		t.Fatal("a failed read was swallowed")
	}
}

func TestPush_EveryScopeEverAskedForNamesSomething(t *testing.T) {
	p := newPushRig(t)
	if _, err := p.svc.Push(context.Background(), Scope{}, "test"); err == nil {
		t.Fatal("an empty scope would recheck nothing, or everything; it must be refused")
	}
}

// Every replica hears the change; the closure is recorded once, by the one that closed it, and every
// replica's long-poll serves it from there. The one that looks second closes and records nothing.
func TestPush_ASessionAnotherReplicaJustClosedIsRecordedOnce(t *testing.T) {
	p := newPushRig(t)
	p.decider.refuseFrom(keyX, projectP, domain.SSHDenyForbidden)
	first := p.push(t, Trigger{Kind: KindKeyRevoked, Subject: keyX})
	second := p.push(t, Trigger{Kind: KindKeyRevoked, Subject: keyX})
	if !slices.Equal(first, []string{p.xOnP}) || len(second) != 0 {
		t.Fatalf("first %v, second %v", first, second)
	}
	if !slices.Equal(p.store.recorded, []string{string(KindKeyRevoked)}) {
		t.Fatalf("recorded %v", p.store.recorded)
	}
	if got := p.store.closes[p.xOnP].Reason; got == "" || got == "closed" {
		t.Fatalf("the second look overwrote the first close reason: %q", got)
	}
}

// A tunnel the bastion itself reported closed is old news, not a push.
func TestPush_ASessionTheBastionClosedItselfIsNotPushed(t *testing.T) {
	p := newPushRig(t)
	if err := p.store.CloseSessions(context.Background(), []Close{{SessionID: p.xOnP, Reason: "client_gone"}}); err != nil {
		t.Fatal(err)
	}
	if got := p.push(t, Trigger{Kind: KindKeyRevoked, Subject: keyX}); len(got) != 0 {
		t.Fatalf("pushed %v", got)
	}
}

func TestPush_AStoreThatCannotCloseOrMarkIsAnErrorTheCallerCanCount(t *testing.T) {
	p := newPushRig(t)
	p.store.failClose = true
	if _, err := p.svc.Push(context.Background(), Scope{KeyID: keyX}, "test"); err == nil {
		t.Fatal("a failed close was swallowed")
	}
	p.store.failClose, p.store.failMark = false, true
	if _, err := p.svc.Push(context.Background(), Scope{KeyID: keyX}, "test"); err == nil {
		t.Fatal("a failed mark was swallowed")
	}
}
