package email

import (
	"strings"
	"testing"
	"time"
)

func sshKeyNotice(added bool) SSHKeyNoticeData {
	expires := time.Date(2027, 12, 7, 10, 0, 0, 0, time.UTC)
	return SSHKeyNoticeData{UserEmail: "dev@example.test", KeyName: "laptop", Fingerprint: "SHA256:nThbg6kXUpJWGl7E1IGOCspRomTxdCARLviKw6E5SY8",
		Algorithm: "ssh-ed25519", Added: added, ExpiresAt: &expires, ProductName: "Excalibase", KeysURL: "https://studio.example.test/account/ssh-keys"}
}

func TestBuildSSHKeyNoticeEmail_SaysWhichKeyWasAdded(t *testing.T) {
	msg, err := BuildSSHKeyNoticeEmail(sshKeyNotice(true))
	if err != nil {
		t.Fatal(err)
	}
	if msg.Subject != "An SSH key was added to your Excalibase account" {
		t.Fatalf("subject = %q", msg.Subject)
	}
	for _, body := range []string{msg.HTMLBody, msg.TextBody} {
		for _, want := range []string{"SHA256:nThbg6kXUpJWGl7E1IGOCspRomTxdCARLviKw6E5SY8", "ssh-ed25519", "laptop", "dev@example.test", "7 December 2027", "https://studio.example.test/account/ssh-keys", "revoke"} {
			if !strings.Contains(body, want) {
				t.Errorf("body lacks %q:\n%s", want, body)
			}
		}
	}
	if msg.Tags["template"] != "ssh_key_added" || msg.Tags["category"] != "transactional" {
		t.Fatalf("tags = %v", msg.Tags)
	}
	if len(msg.To) != 0 {
		t.Fatal("the builder must leave To for the caller")
	}
}

func TestBuildSSHKeyNoticeEmail_SaysWhichKeyWasRevoked(t *testing.T) {
	msg, err := BuildSSHKeyNoticeEmail(sshKeyNotice(false))
	if err != nil {
		t.Fatal(err)
	}
	if msg.Subject != "An SSH key was revoked on your Excalibase account" || msg.Tags["template"] != "ssh_key_revoked" {
		t.Fatalf("subject = %q, tags = %v", msg.Subject, msg.Tags)
	}
	for _, body := range []string{msg.HTMLBody, msg.TextBody} {
		if !strings.Contains(body, "SHA256:nThbg6kXUpJWGl7E1IGOCspRomTxdCARLviKw6E5SY8") || strings.Contains(body, "7 December 2027") {
			t.Errorf("revoke body:\n%s", body)
		}
	}
}

func TestBuildSSHKeyNoticeEmail_AKeyWithNoExpirySaysSo(t *testing.T) {
	data := sshKeyNotice(true)
	data.ExpiresAt = nil
	msg, err := BuildSSHKeyNoticeEmail(data)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msg.TextBody, "does not expire") || !strings.Contains(msg.HTMLBody, "does not expire") {
		t.Fatalf("body:\n%s", msg.TextBody)
	}
}

// The key name is the user's own text: it is never markup and never a new line.
func TestBuildSSHKeyNoticeEmail_EscapesTheKeyName(t *testing.T) {
	data := sshKeyNotice(true)
	data.KeyName = "<script>alert(1)</script>\nBcc: x@evil.test"
	msg, err := BuildSSHKeyNoticeEmail(data)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(msg.HTMLBody, "<script>") {
		t.Fatalf("markup from the name in the html body:\n%s", msg.HTMLBody)
	}
	if strings.Contains(msg.TextBody, "\nBcc:") || strings.Contains(msg.Subject, "script") {
		t.Fatalf("the name broke out of its line:\n%s", msg.TextBody)
	}
}

func TestBuildSSHKeyNoticeEmail_RefusesWithoutAFingerprintOrAddress(t *testing.T) {
	for name, change := range map[string]func(*SSHKeyNoticeData){
		"no fingerprint":   func(d *SSHKeyNoticeData) { d.Fingerprint = "" },
		"no address":       func(d *SSHKeyNoticeData) { d.UserEmail = "" },
		"a display name":   func(d *SSHKeyNoticeData) { d.UserEmail = "Dev <dev@example.test>" },
		"a second address": func(d *SSHKeyNoticeData) { d.UserEmail = "dev@example.test, x@evil.test" },
	} {
		data := sshKeyNotice(true)
		change(&data)
		if _, err := BuildSSHKeyNoticeEmail(data); err == nil {
			t.Errorf("%s: built anyway", name)
		}
	}
}

func TestBuildSSHKeyNoticeEmail_DefaultsTheProductName(t *testing.T) {
	data := sshKeyNotice(true)
	data.ProductName = ""
	msg, err := BuildSSHKeyNoticeEmail(data)
	if err != nil || !strings.Contains(msg.Subject, "Excalibase") {
		t.Fatalf("subject = %q, %v", msg.Subject, err)
	}
}
