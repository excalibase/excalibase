package email

import (
	"errors"
	"strings"
	"testing"
)

const (
	studioOld     = "old@example.test"
	studioNew     = "new@example.test"
	studioLink    = "https://studio.example.test/account/email-change/confirm?token=abc"
	studioRevert  = "https://studio.example.test/account/email-change/revert?token=def"
	studioProduct = "Excalibase"
)

func bodiesContain(t *testing.T, msg Message, wants ...string) {
	t.Helper()
	for _, body := range []string{msg.HTMLBody, msg.TextBody} {
		for _, want := range wants {
			if !strings.Contains(body, want) {
				t.Errorf("body lacks %q:\n%s", want, body)
			}
		}
	}
	if len(msg.To) != 0 || msg.Tags["category"] != "transactional" {
		t.Fatalf("To must be left to the caller; tags %v", msg.Tags)
	}
}

func TestBuildStudioPasswordChangedEmail_NamesTheAccountAndWhatToDo(t *testing.T) {
	msg, err := BuildStudioPasswordChangedEmail(StudioAccountMailData{UserEmail: studioOld, ProductName: studioProduct, IPAddress: "203.0.113.9"})
	if err != nil {
		t.Fatal(err)
	}
	if msg.Subject != "Your Excalibase password was changed" || msg.Tags["template"] != "studio_password_changed" {
		t.Fatalf("subject %q tags %v", msg.Subject, msg.Tags)
	}
	bodiesContain(t, msg, studioOld, "203.0.113.9", "reset")
}

func TestBuildStudioEmailChangeConfirmEmail_SaysOnlyTheAskingAccountCanUseIt(t *testing.T) {
	msg, err := BuildStudioEmailChangeConfirmEmail(StudioAccountMailData{UserEmail: studioNew, LinkURL: studioLink, ExpiresMin: 60, ProductName: studioProduct})
	if err != nil {
		t.Fatal(err)
	}
	if msg.Tags["template"] != "studio_email_change_confirm" {
		t.Fatalf("tags %v", msg.Tags)
	}
	bodiesContain(t, msg, studioLink, "60 minutes", "signed in as the account that asked")
}

func TestBuildStudioEmailTakenEmail_SaysNothingChanged(t *testing.T) {
	msg, err := BuildStudioEmailTakenEmail(StudioAccountMailData{UserEmail: studioNew, ProductName: studioProduct})
	if err != nil {
		t.Fatal(err)
	}
	if msg.Tags["template"] != "studio_email_change_taken" {
		t.Fatalf("tags %v", msg.Tags)
	}
	bodiesContain(t, msg, studioNew, "already has", "Nothing changed")
}

func TestBuildStudioEmailChangedEmail_CarriesTheRevertLink(t *testing.T) {
	msg, err := BuildStudioEmailChangedEmail(StudioAccountMailData{UserEmail: studioOld, NewEmail: studioNew, LinkURL: studioRevert, ExpiresHours: 72, ProductName: studioProduct})
	if err != nil {
		t.Fatal(err)
	}
	if msg.Tags["template"] != "studio_email_changed" {
		t.Fatalf("tags %v", msg.Tags)
	}
	bodiesContain(t, msg, studioOld, studioNew, studioRevert, "72 hours", "every SSH key",
		"Google or GitHub sign-ins linked through "+studioNew+" are removed", "two-step sign-in set up since then")
	for _, body := range []string{msg.HTMLBody, msg.TextBody} {
		if strings.Contains(body, "stay linked") {
			t.Fatalf("the mail says linked sign-ins survive the undo:\n%s", body)
		}
	}
}

func TestBuildStudioEmailRevertedEmail_SaysToSetANewPassword(t *testing.T) {
	msg, err := BuildStudioEmailRevertedEmail(StudioAccountMailData{UserEmail: studioOld, NewEmail: studioNew, LinkURL: "https://studio.example.test/forgot-password", ProductName: studioProduct})
	if err != nil {
		t.Fatal(err)
	}
	if msg.Tags["template"] != "studio_email_reverted" {
		t.Fatalf("tags %v", msg.Tags)
	}
	bodiesContain(t, msg, studioOld, studioNew, "new password", "https://studio.example.test/forgot-password", "every SSH key was revoked")
	for _, body := range []string{msg.HTMLBody, msg.TextBody} {
		if strings.Contains(body, "two-step sign-in set up since the change was removed") {
			t.Fatalf("no second step was removed, yet the mail says one was:\n%s", body)
		}
	}
	removed, err := BuildStudioEmailRevertedEmail(StudioAccountMailData{UserEmail: studioOld, NewEmail: studioNew, LinkURL: "https://studio.example.test/forgot-password",
		ProductName: studioProduct, SecondStepRemoved: true})
	if err != nil {
		t.Fatal(err)
	}
	bodiesContain(t, removed, "two-step sign-in set up since the change was removed")
}

func TestStudioEmailRevertedNamesTheOrganizationsGivenBack(t *testing.T) {
	data := StudioAccountMailData{UserEmail: studioOld, NewEmail: studioNew, LinkURL: "https://studio.example.test/forgot-password", ProductName: studioProduct}
	without, err := BuildStudioEmailRevertedEmail(data)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(without.TextBody, "owner again") || strings.Contains(without.HTMLBody, "owner again") {
		t.Fatal("the mail speaks of ownership although none was given back")
	}
	data.OwnershipReturned = []string{"Team", "Shop"}
	returned, err := BuildStudioEmailRevertedEmail(data)
	if err != nil {
		t.Fatal(err)
	}
	bodiesContain(t, returned, "You are the owner again of: Team, Shop.")
}

// The person an organization was taken from is told; its name, which a user chose, carries no markup or link.
func TestBuildStudioOwnershipTakenBackEmail(t *testing.T) {
	msg, err := BuildStudioOwnershipTakenBackEmail(StudioAccountMailData{UserEmail: studioNew, OrgName: "Team Shop", ProductName: studioProduct})
	if err != nil {
		t.Fatal(err)
	}
	if msg.Tags["template"] != "studio_ownership_taken_back" || msg.Subject != "Ownership of Team Shop on "+studioProduct+" went back to its previous owner" {
		t.Fatalf("tags %v subject %q", msg.Tags, msg.Subject)
	}
	bodiesContain(t, msg, "Team Shop", "went back to its previous owner", studioNew, "contact support")

	long := "<b>Pay</b> http://evil.example/x\r\nBcc: " + strings.Repeat("a", 200)
	hostile, err := BuildStudioOwnershipTakenBackEmail(StudioAccountMailData{UserEmail: studioNew, OrgName: long, ProductName: studioProduct})
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{hostile.Subject, hostile.TextBody, hostile.HTMLBody} {
		if strings.Contains(text, "<b>") || strings.Contains(text, "evil.example") || strings.Contains(text, strings.Repeat("a", 41)) {
			t.Fatalf("the organization's name reached the mail as typed: %s", text)
		}
	}
	nameless, err := BuildStudioOwnershipTakenBackEmail(StudioAccountMailData{UserEmail: studioNew, OrgName: "://", ProductName: studioProduct})
	if err != nil {
		t.Fatal(err)
	}
	bodiesContain(t, nameless, "an organization")
}

func TestBuildStudioEmailRevertedEmail_CleansNamesAndSaysDatabasesComeBack(t *testing.T) {
	data := StudioAccountMailData{UserEmail: studioOld, NewEmail: studioNew, LinkURL: "https://studio.example.test/forgot-password",
		ProductName: studioProduct, OwnershipReturned: []string{"see http://evil.example"}}
	without, err := BuildStudioEmailRevertedEmail(data)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(without.TextBody, "evil.example") || strings.Contains(without.TextBody, "being restored") {
		t.Fatalf("mail:\n%s", without.TextBody)
	}
	data.DatabasesRestoring = true
	with, err := BuildStudioEmailRevertedEmail(data)
	if err != nil {
		t.Fatal(err)
	}
	bodiesContain(t, with, "are being restored", "stay paused until you resume them")
}

func TestStudioAccountMail_RefusesABadAddressOrLink(t *testing.T) {
	cases := map[string]func() (Message, error){
		"display name": func() (Message, error) {
			return BuildStudioPasswordChangedEmail(StudioAccountMailData{UserEmail: "Eve <eve@example.test>"})
		},
		"confirm with no link": func() (Message, error) {
			return BuildStudioEmailChangeConfirmEmail(StudioAccountMailData{UserEmail: studioNew})
		},
		"confirm with a script link": func() (Message, error) {
			return BuildStudioEmailChangeConfirmEmail(StudioAccountMailData{UserEmail: studioNew, LinkURL: "javascript:alert(1)"})
		},
		"changed with no revert link": func() (Message, error) {
			return BuildStudioEmailChangedEmail(StudioAccountMailData{UserEmail: studioOld, NewEmail: studioNew})
		},
		"changed with a bad new address": func() (Message, error) {
			return BuildStudioEmailChangedEmail(StudioAccountMailData{UserEmail: studioOld, NewEmail: "x\r\nBcc: y@example.test", LinkURL: studioRevert})
		},
	}
	for name, build := range cases {
		if _, err := build(); !errors.Is(err, errStudioAccountMail) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestBuildStudioEmailRevertedEmail_ListsWhatWasRevokedAndWhereToTurn(t *testing.T) {
	msg, err := BuildStudioEmailRevertedEmail(StudioAccountMailData{UserEmail: studioOld, NewEmail: studioNew, LinkURL: "https://studio.example.test/forgot-password",
		ProductName: studioProduct, Revoked: []string{"2 service account keys", "1 storage key"}})
	if err != nil {
		t.Fatal(err)
	}
	bodiesContain(t, msg, "Also revoked: 2 service account keys, 1 storage key.", "contact support")
	plain, err := BuildStudioEmailRevertedEmail(StudioAccountMailData{UserEmail: studioOld, NewEmail: studioNew, LinkURL: "https://studio.example.test/forgot-password", ProductName: studioProduct})
	if err != nil {
		t.Fatal(err)
	}
	bodiesContain(t, plain, "contact support")
	if strings.Contains(plain.TextBody, "Also revoked") {
		t.Fatalf("nothing else was revoked, yet the mail lists some:\n%s", plain.TextBody)
	}
}

func TestBuildStudioEmailChangedEmail_SaysTheUndoTakesKeysAndInvites(t *testing.T) {
	msg, err := BuildStudioEmailChangedEmail(StudioAccountMailData{UserEmail: studioOld, NewEmail: studioNew, LinkURL: studioRevert, ProductName: studioProduct, ExpiresHours: 72})
	if err != nil {
		t.Fatal(err)
	}
	bodiesContain(t, msg, "every key and deploy token the account made", "invites sent since")
}

func TestBuildStudioEmailChangedEmail_SaysWhatTheUndoListsInsteadOfUndoing(t *testing.T) {
	msg, err := BuildStudioEmailChangedEmail(StudioAccountMailData{UserEmail: studioOld, NewEmail: studioNew, LinkURL: studioRevert, ProductName: studioProduct, ExpiresHours: 72, CutOffHours: 12})
	if err != nil {
		t.Fatal(err)
	}
	bodiesContain(t, msg, "invites sent since 12 hours before", "removes members the account added", "listed for you to review, not undone")
}

func TestBuildStudioEmailRevertedEmail_ListsWhatWasNotUndone(t *testing.T) {
	msg, err := BuildStudioEmailRevertedEmail(StudioAccountMailData{UserEmail: studioOld, NewEmail: studioNew, LinkURL: "https://studio.example.test/forgot-password",
		ProductName: studioProduct, Listed: []string{"2 role or access changes", "1 policy edit"}, ReviewURL: "https://studio.example.test/account/security"})
	if err != nil {
		t.Fatal(err)
	}
	bodiesContain(t, msg, "not undone; review them on", "https://studio.example.test/account/security", "2 role or access changes, 1 policy edit.")
}

func TestStudioSignInLinkedMail_NamesProviderTimeAndSupport(t *testing.T) {
	msg, err := BuildStudioSignInLinkedEmail(StudioAccountMailData{UserEmail: studioOld, Provider: "google",
		LinkedAt: "24 December 2026, 15:04 UTC", SupportEmail: "support@example.test", ProductName: studioProduct})
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{msg.TextBody, msg.HTMLBody} {
		for _, want := range []string{"Google sign-in", studioOld, "24 December 2026, 15:04 UTC", "support@example.test"} {
			if !strings.Contains(body, want) {
				t.Errorf("missing %q in %s", want, body)
			}
		}
	}
	if msg.Subject != "Google sign-in was added to your "+studioProduct+" account" {
		t.Errorf("subject %q", msg.Subject)
	}
}

func TestStudioSignInLinkedMail_RefusesAnUnknownProvider(t *testing.T) {
	for _, provider := range []string{"", "email", "gitlab"} {
		if _, err := BuildStudioSignInLinkedEmail(StudioAccountMailData{UserEmail: studioOld, Provider: provider}); err == nil {
			t.Errorf("built a mail for provider %q", provider)
		}
	}
}
