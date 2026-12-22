package email

import (
	"strings"
	"testing"
)

func stuckData() AccountDeletionData {
	d := deletionData()
	d.StuckProjects = []string{"Shop", "Blog <b>"}
	return d
}

func TestBuildAccountDeletionStuckEmail_SaysWhatBlocksInTheHoldersWords(t *testing.T) {
	msg, err := BuildAccountDeletionStuckEmail(stuckData())
	if err != nil {
		t.Fatal(err)
	}
	if msg.Subject != "Deleting your Excalibase account is taking longer than expected" || msg.Tags["template"] != "account_delete_stuck" {
		t.Fatalf("subject %q tags %v", msg.Subject, msg.Tags)
	}
	assertBodies(t, msg, deleteTestAddress, "Shop", "not finished", "another message")
	if strings.Contains(msg.HTMLBody, "<b>") || !strings.Contains(msg.HTMLBody, "Blog &lt;b&gt;") {
		t.Fatalf("a project name must be escaped in the HTML body:\n%s", msg.HTMLBody)
	}
}

func TestBuildAccountDeletionStuckEmail_NamesOrgsAndNeverTheInternals(t *testing.T) {
	d := deletionData()
	d.StuckOrgs = []string{"Team Orange"}
	msg, err := BuildAccountDeletionStuckEmail(d)
	if err != nil {
		t.Fatal(err)
	}
	assertBodies(t, msg, "Team Orange", "other members")
	for _, internal := range []string{"prj-", "FAILED", "namespace", "sweep", "alert", "Kubernetes", "admin"} {
		if strings.Contains(msg.TextBody, internal) {
			t.Errorf("the mail says %q, which a customer must never read:\n%s", internal, msg.TextBody)
		}
	}
}

func TestBuildAccountDeletionStuckEmail_WithNothingNamedStillSaysItIsNotFinished(t *testing.T) {
	msg, err := BuildAccountDeletionStuckEmail(deletionData())
	if err != nil {
		t.Fatal(err)
	}
	assertBodies(t, msg, "not finished")
}

func TestBuildAccountDeletionStuckEmail_RefusesAnAddressThatIsNotPlain(t *testing.T) {
	d := stuckData()
	d.UserEmail = "a@example.test\r\nBcc: x@example.test"
	if _, err := BuildAccountDeletionStuckEmail(d); err == nil {
		t.Fatal("built a mail to a header-injection address")
	}
}
