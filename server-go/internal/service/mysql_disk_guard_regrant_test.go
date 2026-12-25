package service

import (
	"testing"
	"time"
)

// A password reset or a reconcile grants everything again: a session opened before the next look
// began with those rights, so it is ended with the others once they are taken back.
func TestMySQLGuardEndsTheSessionsAgainAfterRightsWereGivenBack(t *testing.T) {
	pods := &sessionPods{open: []string{"41"}}
	lab, err := heldSessionLab(t, pods)
	if err != nil || !lab.writersEnded() {
		t.Fatalf("err %v, writers ended %v", err, lab.writersEnded())
	}
	pods.open = []string{"57"}
	lab.pods.granted = true
	lab.look()
	if len(pods.open) != 0 || !lab.writersEnded() {
		t.Fatalf("open %v, writers ended %v", pods.open, lab.writersEnded())
	}
}

// Without rights given back, sessions opened under the hold are left alone.
func TestMySQLGuardLeavesSessionsAloneWhileNothingWasGivenBack(t *testing.T) {
	pods := &sessionPods{open: []string{"41"}}
	lab, err := heldSessionLab(t, pods)
	if err != nil {
		t.Fatal(err)
	}
	pods.open = []string{"57"}
	lab.look()
	if len(pods.open) != 1 {
		t.Fatalf("open %v", pods.open)
	}
}

// The note says the sessions are still to be ended before the rights are taken, so a platform
// stopped in between, or a session that stays, is come back to.
func TestMySQLGuardNotesUnendedSessionsBeforeTakingRightsBack(t *testing.T) {
	pods := &sessionPods{open: []string{"41"}}
	lab, err := heldSessionLab(t, pods)
	if err != nil {
		t.Fatal(err)
	}
	pods.open, pods.stays = []string{"57"}, "57"
	lab.pods.granted = true
	lab.clock = lab.clock.Add(DiskGuardInterval)
	started := time.Now()
	if err := lab.guard.Check(t.Context(), lab.inst); err == nil || lab.writersEnded() {
		t.Fatalf("err %v, writers ended %v", err, lab.writersEnded())
	}
	if took := time.Since(started); took < (mysqlEndSessionTries-1)*mysqlEndSessionPause {
		t.Fatalf("the tries ran without a pause: %v", took)
	}
}
