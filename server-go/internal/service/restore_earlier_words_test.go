package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1286: a refusal that took no copy repeats what an earlier restore left, and says that it is the earlier one.
func TestARefusalThatCopiedNothingDoesNotSpeakOfTheEarlierRestoreAsThisOne(t *testing.T) {
	project := inPlaceProject()
	project.Status, project.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepRestoreStopped
	held := "this restore has not succeeded; the data from just before it is in backup older-1. " +
		"What the database held before this try is in backup older-2"
	project.FailureReason = held
	w, restorer := newInPlaceWorld(t, project)
	w.stopErr = errInjectedStop

	err := restorer.Restore(context.Background(), w, "proj-a", restoreAt())

	var outcome *InPlaceRestoreError
	if !errors.As(err, &outcome) {
		t.Fatalf("answer = %v", err)
	}
	want := RestoreUncopied + ". An earlier restore did not succeed; the data from just before it is in backup older-1. " +
		"What the database held before a later try is in backup older-2"
	if outcome.Public != want {
		t.Errorf("answer:\n %q\nwant\n %q", outcome.Public, want)
	}
	if page := stopRowOf(t, w).FailureReason; !strings.HasPrefix(page, held) {
		t.Errorf("the page changed: %q", page)
	}
}
