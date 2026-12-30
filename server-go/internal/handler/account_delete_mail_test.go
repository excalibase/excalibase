package handler

import (
	"bytes"
	"context"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/emailhash"
)

func newTestDeletionMailer(sender *recordingSender, studioURL string) *AccountDeletionMailer {
	mailer := NewAccountDeletionMailer(sender, studioURL, "Excalibase")
	mailer.run = func(send func()) { send() }
	return mailer
}

func TestAccountDeletionMailer_CancelLinkCarriesTheTokenInTheFragment(t *testing.T) {
	sender := &recordingSender{}
	mailer := newTestDeletionMailer(sender, "https://studio.example.test/")
	mailer.DeletionRequested(context.Background(), "dev@example.test", time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC), "tok-123")
	if len(sender.sent) != 1 || sender.sent[0].To[0] != "dev@example.test" {
		t.Fatalf("sent %+v", sender.sent)
	}
	if !strings.Contains(sender.sent[0].TextBody, "https://studio.example.test/account/delete/cancel#token=tok-123") {
		t.Fatalf("body %s", sender.sent[0].TextBody)
	}
}

func TestAccountDeletionMailer_ConfirmLinkOfADeleteNowIsMarked(t *testing.T) {
	sender := &recordingSender{}
	mailer := newTestDeletionMailer(sender, "https://studio.example.test")
	for _, deleteNow := range []bool{false, true} {
		if err := mailer.DeletionConfirm(context.Background(), "dev@example.test", "tok", deleteNow); err != nil {
			t.Fatal(err)
		}
	}
	plain, now := sender.sent[0].TextBody, sender.sent[1].TextBody
	if !strings.Contains(plain, "/account/delete/confirm#token=tok") || strings.Contains(plain, "backups") {
		t.Fatalf("plain %s", plain)
	}
	if !strings.Contains(now, "/account/delete/confirm#now=1&token=tok") || !strings.Contains(now, "backups") {
		t.Fatalf("delete now %s", now)
	}
}

func TestAccountDeletionMailer_NoStudioURLMeansNoMail(t *testing.T) {
	mailer := newTestDeletionMailer(&recordingSender{}, "")
	if mailer.CanMail() {
		t.Fatal("a mailer with no Studio address claimed it can mail links")
	}
	if err := mailer.DeletionConfirm(context.Background(), "dev@example.test", "tok", false); err == nil {
		t.Fatal("a confirmation was sent without a link")
	}
}

func TestAccountDeletionMailer_TeamOwnersAndTransferSides(t *testing.T) {
	sender := &recordingSender{}
	mailer := newTestDeletionMailer(sender, "https://studio.example.test")
	mailer.TeamKeysRevoked(context.Background(), []string{"o1@example.test", "o2@example.test"}, "Team", "dev@example.test",
		[]accountdelete.Key{{Kind: accountdelete.KeyS3, Name: "backup"}, {Kind: accountdelete.KeySiteDeploy, Name: "ci"}})
	if len(sender.sent) != 2 || !strings.Contains(sender.sent[0].TextBody, `S3 key "backup"`) || !strings.Contains(sender.sent[1].TextBody, `site deploy token "ci"`) {
		t.Fatalf("team mails %+v", sender.sent)
	}
	mailer.OwnershipTransferred(&accountdelete.Transfer{OrgName: "Team", FromEmail: "old@example.test", ToEmail: "new@example.test"})
	if len(sender.sent) != 4 || sender.sent[2].To[0] != "old@example.test" || sender.sent[3].To[0] != "new@example.test" {
		t.Fatalf("transfer mails %+v", sender.sent[2:])
	}
}

func TestAccountDeletionMailer_DeleteNowLinkGoesToItsOwnPageWithTheTokenInTheFragment(t *testing.T) {
	sender := &recordingSender{}
	mailer := newTestDeletionMailer(sender, "https://studio.example.test/")
	if err := mailer.DeletionNowConfirm(context.Background(), "dev@example.test", "tok-now"); err != nil {
		t.Fatal(err)
	}
	if len(sender.sent) != 1 || sender.sent[0].To[0] != "dev@example.test" ||
		!strings.Contains(sender.sent[0].TextBody, "https://studio.example.test/account/delete/now#token=tok-now") {
		t.Fatalf("sent %+v", sender.sent)
	}
	if err := newTestDeletionMailer(&recordingSender{}, "").DeletionNowConfirm(context.Background(), "dev@example.test", "tok"); err == nil {
		t.Fatal("a link was mailed with no Studio address")
	}
}

// A deletion stuck long enough has the leaver's address hashed: only the new owner is mailed (EXC-1324).
func TestAccountDeletionMailer_AHashedAddressIsNotMailed(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	sender := &recordingSender{}
	newTestDeletionMailer(sender, "https://studio.example.test").OwnershipTransferred(
		&accountdelete.Transfer{OrgName: "Team", FromEmail: emailhash.Prefix + "ab12", ToEmail: "new@example.test"})
	// Skipped, not tried and refused: nothing is logged as an error.
	if len(sender.sent) != 1 || sender.sent[0].To[0] != "new@example.test" || strings.Contains(logged.String(), "ERROR") {
		t.Fatalf("mails %+v, logged %s", sender.sent, logged.String())
	}
}
