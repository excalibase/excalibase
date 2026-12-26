package handler

import (
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// An undo mails the account, and whoever each organization was taken back from.
func TestStudioAccountMailer_RevertedTellsTheFormerNewOwner(t *testing.T) {
	sender := &recordingSender{}
	mailer := NewStudioAccountMailer(sender, testStudioURL, "Excalibase")
	mailer.run = func(send func()) { send() }

	mailer.Reverted("u-1", &domain.StudioEmailRevert{
		Change:            domain.StudioEmailChange{OldEmail: "old@example.test", NewEmail: "new@example.test"},
		OwnershipReturned: []string{"Team"},
		OwnershipTaken:    []domain.TakenOwnership{{OrgName: "Team", Email: "helper@example.test"}},
	})

	if len(sender.sent) != 2 || sender.sent[0].To[0] != "old@example.test" || sender.sent[1].To[0] != "helper@example.test" {
		t.Fatalf("sent %+v", sender.sent)
	}
	if !strings.Contains(sender.sent[0].TextBody, "owner again of: Team.") {
		t.Fatalf("the account is not told what it got back: %s", sender.sent[0].TextBody)
	}
	if got := sender.sent[1].Tags["template"]; got != "studio_ownership_taken_back" {
		t.Fatalf("template %s", got)
	}
}
