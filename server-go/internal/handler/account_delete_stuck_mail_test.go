package handler

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/email"
)

func TestAccountDeletionMailer_StuckNoticeIsSentToTheHolderWithWhatBlocks(t *testing.T) {
	sender := &recordingSender{}
	mailer := newTestDeletionMailer(sender, "https://studio.example.test")
	err := mailer.DeletionStuck(context.Background(), "dev@example.test", accountdelete.StuckNotice{Projects: []string{"Shop"}, Orgs: []string{"Team Orange"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(sender.sent) != 1 || sender.sent[0].To[0] != "dev@example.test" {
		t.Fatalf("sent %+v", sender.sent)
	}
	body := sender.sent[0].TextBody
	if !strings.Contains(body, "Shop") || !strings.Contains(body, "Team Orange") || !strings.Contains(body, "not finished") {
		t.Fatalf("body %s", body)
	}
}

func TestAccountDeletionMailer_StuckNoticeReportsAFailedSendSoTheClaimIsGivenBack(t *testing.T) {
	sender := &recordingSender{err: errors.New("smtp down")}
	mailer := newTestDeletionMailer(sender, "https://studio.example.test")
	if err := mailer.DeletionStuck(context.Background(), "dev@example.test", accountdelete.StuckNotice{}); err == nil {
		t.Fatal("a failed send was reported as sent: the claim would never be given back")
	}
	if err := newTestDeletionMailer(&recordingSender{}, "").DeletionStuck(context.Background(), "dev@example.test", accountdelete.StuckNotice{}); !errors.Is(err, email.ErrNotConfigured) {
		t.Fatalf("with no Studio address: %v, want ErrNotConfigured", err)
	}
	if err := mailer.DeletionStuck(context.Background(), "not an address", accountdelete.StuckNotice{}); err == nil {
		t.Fatal("a notice was built for a bad address")
	}
}
