package handler

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// A project whose add of a database failed reads the add's sentence; a failed create reads its own.
func TestAProjectWithAFailedAddReadsTheAddSentence(t *testing.T) {
	added := &domain.DatabaseInstance{NoDatabase: true, Status: string(domain.StatusActive), FailureReason: domain.MsgNoRoomForDatabase}
	if got := visibleTo(context.Background(), added).FailureMessage; got != domain.MsgNoRoomForAddedDatabase {
		t.Errorf("after an add: %q", got)
	}
	created := &domain.DatabaseInstance{Status: string(domain.StageFailed), FailureReason: domain.MsgNoRoomForDatabase}
	if got := visibleTo(context.Background(), created).FailureMessage; got != domain.MsgNoRoomForDatabase {
		t.Errorf("after a create: %q", got)
	}
}

// The answer to a refused pause or resume carries the same sentence the project view does.
func TestAFailedPauseAfterAFailedAddReadsTheAddSentence(t *testing.T) {
	store := &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{
		"p1": {ProjectID: "p1", NoDatabase: true, Status: string(domain.StatusActive), FailureReason: domain.MsgNoRoomForDatabase},
	}}
	w := httptest.NewRecorder()
	(&ProvisioningHandler{instances: store}).writeLifecycleError(userContext("user"), w, "p1", errors.New("boom"))
	if !strings.Contains(w.Body.String(), domain.MsgNoRoomForAddedDatabase) {
		t.Errorf("answer: %s", w.Body.String())
	}
}
