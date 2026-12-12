package cpclient

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/sshbastion"
)

const denyBody = `{"cursor":"42","snapshot":true,"entries":[{"cidr":"203.0.113.7/32","expiresAt":"2026-12-12T10:15:00Z"},{"cidr":"2001:db8:1:2::/64","expiresAt":"2026-12-12T09:00:00Z"}]}`

func TestDenyAfterPullsWithTheTokenAndMapsThePage(t *testing.T) {
	cp, srv := newControlPlane(t)
	cp.answer(pathDenyList, jsonAnswer(http.StatusOK, denyBody))
	page, err := newTestClient(t, srv, nil).DenyAfter(context.Background(), "")
	if err != nil {
		t.Fatalf("DenyAfter: %v", err)
	}
	want := sshbastion.DenyPage{Cursor: "42", Snapshot: true, Entries: []sshbastion.DenyEntry{
		{CIDR: "203.0.113.7/32", ExpiresAt: time.Date(2026, 12, 12, 10, 15, 0, 0, time.UTC)},
		{CIDR: "2001:db8:1:2::/64", ExpiresAt: time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)},
	}}
	if page.Cursor != want.Cursor || !page.Snapshot || len(page.Entries) != 2 ||
		page.Entries[0] != want.Entries[0] || !page.Entries[1].ExpiresAt.Equal(want.Entries[1].ExpiresAt) || page.Entries[1].CIDR != want.Entries[1].CIDR {
		t.Fatalf("page = %+v, want %+v", page, want)
	}
	req := cp.last(t)
	if req.method != http.MethodGet || req.path != "/internal/ssh/denylist" || req.query != "" || req.auth != "Bearer "+testToken {
		t.Fatalf("sent %s %s?%s auth %q", req.method, req.path, req.query, req.auth)
	}
}

func TestDenyAfterSendsTheCursorItWasGiven(t *testing.T) {
	cp, srv := newControlPlane(t)
	cp.answer(pathDenyList, jsonAnswer(http.StatusOK, `{"cursor":"43","snapshot":false,"entries":[]}`))
	page, err := newTestClient(t, srv, nil).DenyAfter(context.Background(), "42")
	if err != nil || page.Snapshot || page.Cursor != "43" || page.Entries == nil {
		t.Fatalf("page = %+v, %v", page, err)
	}
	if req := cp.last(t); req.query != "after=42" {
		t.Fatalf("query = %q", req.query)
	}
}

// A page the bastion cannot trust whole changes nothing: an entry with no
// expiry would read as lifted, so it is refused with the page.
func TestDenyAfterFailsClosed(t *testing.T) {
	assertFailsClosed(t, pathDenyList, denyBody, maxDenyReply, func(c *Client) error {
		_, err := c.DenyAfter(context.Background(), "")
		return err
	})
	for name, body := range map[string]string{
		"no cursor":     `{"snapshot":true,"entries":[]}`,
		"bad cursor":    `{"cursor":"x1","snapshot":true,"entries":[]}`,
		"no entries":    `{"cursor":"1","snapshot":true}`,
		"null entries":  `{"cursor":"1","snapshot":true,"entries":null}`,
		"bad cidr":      `{"cursor":"1","snapshot":true,"entries":[{"cidr":"nope","expiresAt":"2026-12-12T10:15:00Z"}]}`,
		"no expiry":     `{"cursor":"1","snapshot":true,"entries":[{"cidr":"203.0.113.7/32"}]}`,
		"no snapshot":   `{"cursor":"1","entries":[]}`,
		"not a string":  `{"cursor":1,"snapshot":true,"entries":[]}`,
		"unmasked cidr": `{"cursor":"1","snapshot":true,"entries":[{"cidr":"2001:db8:1:2::1/64","expiresAt":"2026-12-12T10:15:00Z"}]}`,
	} {
		cp, srv := newControlPlane(t)
		cp.answer(pathDenyList, jsonAnswer(http.StatusOK, body))
		if _, err := newTestClient(t, srv, nil).DenyAfter(context.Background(), ""); err == nil {
			t.Errorf("%s: pull succeeded", name)
		}
	}
}

func TestSendEventsReportsEachEvent(t *testing.T) {
	cp, srv := newControlPlane(t)
	cp.answer(pathReport, jsonAnswer(http.StatusOK, `{"dropped":0}`))
	at := time.Date(2026, 12, 12, 10, 15, 0, 0, time.UTC)
	events := []sshbastion.EventReport{{At: at, Outcome: "key_churn", Reason: "churn", KeyID: testKeyID, Fingerprint: "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", ClientIP: "203.0.113.7", Count: 1}}
	if err := newTestClient(t, srv, nil).SendEvents(context.Background(), events); err != nil {
		t.Fatalf("SendEvents: %v", err)
	}
	req := cp.last(t)
	want := `{"closes":[],"events":[{"at":"2026-12-12T10:15:00Z","outcome":"key_churn","reason":"churn","keyId":"` + testKeyID +
		`","fingerprint":"SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA","clientIp":"203.0.113.7","count":1}]}`
	if req.method != http.MethodPost || req.path != pathReport || req.auth != "Bearer "+testToken || string(req.body) != want {
		t.Fatalf("sent %s %s %s auth %q", req.method, req.path, req.body, req.auth)
	}
}

func TestSendEventsFailsClosed(t *testing.T) {
	events := []sshbastion.EventReport{{At: time.Now(), Outcome: "auth_failed", Reason: "no_login", ClientIP: "203.0.113.7", Count: 1}}
	assertFailsClosed(t, pathReport, `{"dropped":0}`, maxReportReply, func(c *Client) error {
		return c.SendEvents(context.Background(), events)
	})
	cp, srv := newControlPlane(t)
	cp.answer(pathReport, jsonAnswer(http.StatusOK, `{}`))
	if err := newTestClient(t, srv, nil).SendEvents(context.Background(), events); err == nil {
		t.Fatal("an answer without its dropped count was taken")
	}
}
