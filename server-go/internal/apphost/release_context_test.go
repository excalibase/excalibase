package apphost

import (
	"context"
	"errors"
	"testing"
)

func TestOnlyAMarkedContextIsForARelease(t *testing.T) {
	if IsForRelease(context.Background()) {
		t.Error("an owner's start reads as a release's")
	}
	if !IsForRelease(context.WithoutCancel(ForRelease(context.Background()))) {
		t.Error("the mark is lost once the start is detached from its request")
	}
	if !errors.Is(ErrStartRefused, ErrStartFailed) {
		t.Error("a refused start is not a failed one")
	}
}

// Each start leaves alone what it did not stop; its owner's own start is held back by nothing.
func TestAStartLeavesAloneWhatItDidNotStop(t *testing.T) {
	owner := context.Background()
	release, credit := ForRelease(owner), ForCredit(owner)
	if !IsForRelease(credit) {
		t.Error("a start for credit is held to the project's state like a release's")
	}
	for _, tt := range []struct {
		status          string
		by              StoppedBy
		release, credit bool
	}{
		{StatusStopped, StopByCredit, true, false},
		{StatusPausing, StopByCredit, true, false},
		{StatusStopped, "", false, false}, // stopped by a server older than the name
		{StatusStopped, StopByOwner, true, true},
		{StatusPausing, StopByOwner, true, true},
		{StatusStopped, StopBySuspension, false, true},
		{StatusStopped, StopByCrashGuard, false, true},
		{StatusResuming, StopByOwner, false, false}, // the name says nothing of an app that is not stopped
	} {
		app := &App{Status: tt.status, StoppedBy: tt.by}
		if app.LeftAloneBy(owner) || app.LeftAloneBy(release) != tt.release || app.LeftAloneBy(credit) != tt.credit {
			t.Errorf("%s by %q: owner %t, release %t, credit %t", tt.status, tt.by, app.LeftAloneBy(owner), app.LeftAloneBy(release), app.LeftAloneBy(credit))
		}
	}
}
