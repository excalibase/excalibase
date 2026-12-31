//go:build integration

package handler

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// A project that is between two states during the release opens once that is over, also when the account has no app
// whose failed start would keep the note.
func TestAnAccountWithNoAppsReleasedWhileItsProjectIsBetweenStatesOpensAfterwards(t *testing.T) {
	for _, status := range []domain.ProvisioningStage{domain.StatusRestoring, domain.StatusUpgrading, domain.StatusResuming, domain.StatusPausing} {
		t.Run(string(status), func(t *testing.T) {
			f := newFinishFixture(t)
			if _, err := f.store.DB().Exec(`DELETE FROM apps`); err != nil {
				t.Fatal(err)
			}
			f.suspend()
			f.projectStatus(string(status))
			result, err := f.suspensions.Unsuspend(context.Background(), adminconsole.Actor{ID: platformAdminID}, testAliceID, "appeal")
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("the answer to staff: serving failed %v", result.ServingFailed)
			f.pass(4)
			f.pass(9)
			f.projectStatus("ACTIVE")
			f.pass(9)
			f.pass(9)
			if f.sites.isShut() || f.port.isShut() || f.functionsShut() {
				t.Errorf("closed after it ended: sites %v, functions %v, database port %v", f.sites.isShut(), f.functionsShut(), f.port.isShut())
			}
			if f.noted() != 0 {
				t.Error("the note stays for ever")
			}
		})
	}
}

// The loop as the server runs it, on two servers: one dies half way through a suspension, the row waits its two quiet
// minutes, and the others close the account with no click.
func TestTheRunningLoopOfTwoServersClosesWhatADeadOneLeft(t *testing.T) {
	f := revFixture(t)
	_, _ = f.server(3).Suspend(context.Background(), revActor, testAliceID, adminconsole.Reason{Text: "abuse", Code: adminconsole.ReasonOther})
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	for range 2 {
		go f.server(-1).RunQueue(ctx, 50*time.Millisecond)
	}
	time.Sleep(time.Second)
	if f.notes() == "" {
		t.Fatal("taken before its quiet time")
	}
	f.age(9)
	f.waitFor("the other servers to finish the row", func() bool { return f.notes() == "" })
	f.wantAllClosed()
	if got := f.notes(); got != "" {
		t.Errorf("note left: %s", got)
	}
}
