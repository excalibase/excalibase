package email

import (
	"strings"
	"testing"
)

// The product name is a setting, so no article may stand before it: "a Excalibase account" is what a customer read.
func TestMailsPutNoArticleBeforeTheProductName(t *testing.T) {
	account := StudioAccountMailData{UserEmail: "a@x.test", NewEmail: "b@x.test", LinkURL: "https://studio.test/x", OrgName: "Acme", Provider: "google"}
	builds := map[string]func() (Message, error){
		"password changed": func() (Message, error) { return BuildStudioPasswordChangedEmail(account) },
		"confirm address":  func() (Message, error) { return BuildStudioEmailChangeConfirmEmail(account) },
		"address taken":    func() (Message, error) { return BuildStudioEmailTakenEmail(account) },
		"address changed":  func() (Message, error) { return BuildStudioEmailChangedEmail(account) },
		"change undone":    func() (Message, error) { return BuildStudioEmailRevertedEmail(account) },
		"ownership back":   func() (Message, error) { return BuildStudioOwnershipTakenBackEmail(account) },
		"sign-in linked":   func() (Message, error) { return BuildStudioSignInLinkedEmail(account) },
		"account exists":   func() (Message, error) { return BuildAccountExistsEmail(AccountExistsData{UserEmail: "a@x.test"}) },
		"username taken": func() (Message, error) {
			return BuildAccountExistsEmail(AccountExistsData{UserEmail: "a@x.test", UsernameTaken: true})
		},
	}
	for name, build := range builds {
		msg, err := build()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !strings.Contains(msg.TextBody+msg.Subject+msg.HTMLBody, "Excalibase") {
			t.Errorf("%s does not name the product", name)
		}
		for _, part := range []string{msg.Subject, msg.TextBody, msg.HTMLBody} {
			for _, article := range []string{" a Excalibase", " an Excalibase", ">a Excalibase"} {
				if strings.Contains(part, article) {
					t.Errorf("%s says %q", name, article)
				}
			}
		}
	}
}
