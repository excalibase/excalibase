package email

import (
	"strings"
	"testing"
	"time"
)

const (
	deleteTestAddress = "dev@example.test"
	deleteTestCancel  = "https://studio.example.test/account/delete/cancel#token=abc"
)

func deletionData() AccountDeletionData {
	return AccountDeletionData{UserEmail: deleteTestAddress, ProductName: "Excalibase",
		DueAt: time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC), CancelURL: deleteTestCancel}
}

func assertBodies(t *testing.T, msg Message, want ...string) {
	t.Helper()
	for _, body := range []string{msg.HTMLBody, msg.TextBody} {
		for _, text := range want {
			if !strings.Contains(body, text) {
				t.Errorf("body lacks %q:\n%s", text, body)
			}
		}
	}
	if len(msg.To) != 0 || msg.Tags["category"] != "transactional" {
		t.Fatalf("to %v tags %v", msg.To, msg.Tags)
	}
}

func TestBuildAccountDeletionRequestedEmail_CarriesTheCancelLinkAndDate(t *testing.T) {
	msg, err := BuildAccountDeletionRequestedEmail(deletionData())
	if err != nil {
		t.Fatal(err)
	}
	if msg.Subject != "Your Excalibase account will be deleted on 18 December 2026" || msg.Tags["template"] != "account_delete_requested" {
		t.Fatalf("subject %q tags %v", msg.Subject, msg.Tags)
	}
	assertBodies(t, msg, deleteTestAddress, deleteTestCancel, "18 December 2026", "signed out", "new keys")
	// A cancel brings the projects back paused: the mail says so and how to start them.
	assertBodies(t, msg, "Paused databases and apps do not start by themselves", "press Resume database, then start the apps that were running with one button")
}

func TestBuildAccountDeletionRequestedEmail_RefusesALinkThatIsNotHTTP(t *testing.T) {
	data := deletionData()
	data.CancelURL = "javascript:alert(1)"
	if _, err := BuildAccountDeletionRequestedEmail(data); err == nil {
		t.Fatal("built a mail with a non-http cancel link")
	}
	data = deletionData()
	data.UserEmail = "a@example.test\r\nBcc: x@example.test"
	if _, err := BuildAccountDeletionRequestedEmail(data); err == nil {
		t.Fatal("built a mail to a header-injection address")
	}
}

func TestBuildAccountDeletionConfirmEmail(t *testing.T) {
	data := deletionData()
	data.ConfirmURL, data.ExpiresMin = "https://studio.example.test/account/delete/confirm#token=xyz", 30
	msg, err := BuildAccountDeletionConfirmEmail(data)
	if err != nil {
		t.Fatal(err)
	}
	if msg.Tags["template"] != "account_delete_confirm" {
		t.Fatalf("tags %v", msg.Tags)
	}
	assertBodies(t, msg, data.ConfirmURL, "30 minutes")
}

// An account with no password that asked for delete now confirms it from this mail, so it must say what goes.
func TestBuildAccountDeletionConfirmEmail_DeleteNowSaysBackupsGoForGood(t *testing.T) {
	data := deletionData()
	data.ConfirmURL, data.ExpiresMin, data.DeleteNow = "https://studio.example.test/account/delete/confirm#now=1&token=xyz", 30, true
	msg, err := BuildAccountDeletionConfirmEmail(data)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msg.Subject, "deleted now") {
		t.Fatalf("subject %q", msg.Subject)
	}
	assertBodies(t, msg, "30 minutes", "backups", "cannot be brought back")
}

func TestBuildAccountDeletedEmail(t *testing.T) {
	msg, err := BuildAccountDeletedEmail(deletionData())
	if err != nil {
		t.Fatal(err)
	}
	if msg.Subject != "Your Excalibase account has been deleted" || msg.Tags["template"] != "account_deleted" {
		t.Fatalf("subject %q tags %v", msg.Subject, msg.Tags)
	}
	assertBodies(t, msg, deleteTestAddress)
}

func TestBuildTeamKeysRevokedEmail_ListsTheKeys(t *testing.T) {
	data := AccountDeletionData{UserEmail: "owner@example.test", ProductName: "Excalibase", OrgName: "Team <b>", MemberEmail: deleteTestAddress,
		Keys: []string{"S3 key \"backup\"", "deploy token \"ci\""}}
	msg, err := BuildTeamKeysRevokedEmail(data)
	if err != nil {
		t.Fatal(err)
	}
	if msg.Tags["template"] != "account_delete_team_keys" {
		t.Fatalf("tags %v", msg.Tags)
	}
	assertBodies(t, msg, deleteTestAddress, "backup", "ci")
	if strings.Contains(msg.HTMLBody, "Team <b>") {
		t.Fatal("the org name was not escaped in the HTML body")
	}
}

func TestBuildOwnershipTransferredEmail(t *testing.T) {
	data := AccountDeletionData{UserEmail: "old@example.test", ProductName: "Excalibase", OrgName: "Team", MemberEmail: "new@example.test"}
	msg, err := BuildOwnershipTransferredEmail(data)
	if err != nil {
		t.Fatal(err)
	}
	if msg.Subject != "Ownership of Team on Excalibase was transferred" || msg.Tags["template"] != "org_ownership_transferred" {
		t.Fatalf("subject %q tags %v", msg.Subject, msg.Tags)
	}
	assertBodies(t, msg, "old@example.test", "new@example.test", "Team")
}

func TestBuildAccountDeletionRequestedEmail_OffersDeleteNowAndSaysItCannotBeUndone(t *testing.T) {
	msg, err := BuildAccountDeletionRequestedEmail(deletionData())
	if err != nil {
		t.Fatal(err)
	}
	assertBodies(t, msg, "delete everything now", "cannot be undone")
}

func TestBuildAccountDeleteNowConfirmEmail(t *testing.T) {
	data := deletionData()
	data.ConfirmURL, data.ExpiresMin = "https://studio.example.test/account/delete/now#token=xyz", 30
	msg, err := BuildAccountDeleteNowConfirmEmail(data)
	if err != nil {
		t.Fatal(err)
	}
	if msg.Subject != "Confirm that you want your Excalibase account deleted now" || msg.Tags["template"] != "account_delete_now_confirm" {
		t.Fatalf("subject %q tags %v", msg.Subject, msg.Tags)
	}
	assertBodies(t, msg, data.ConfirmURL, "30 minutes", "cannot be brought back", "cancel the deletion")
	data.ConfirmURL = "javascript:alert(1)"
	if _, err := BuildAccountDeleteNowConfirmEmail(data); err == nil {
		t.Fatal("built a mail with a non-http link")
	}
	data.ConfirmURL, data.ExpiresMin = "https://studio.example.test/x", 0
	if _, err := BuildAccountDeleteNowConfirmEmail(data); err == nil {
		t.Fatal("built a mail with no expiry")
	}
}
