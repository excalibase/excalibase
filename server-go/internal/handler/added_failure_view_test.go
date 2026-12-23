package handler

import (
	"context"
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
