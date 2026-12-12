package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/sshbastion"
	"github.com/excalibase/provisioning-poc/internal/sshbastion/cpclient"
	"github.com/excalibase/provisioning-poc/internal/sshkeys"
	"github.com/excalibase/provisioning-poc/internal/sshtunnel"
	"github.com/go-chi/chi/v5"
)

const (
	contractKeyID       = "sshk_11111111111111111111111111111111"
	contractFingerprint = "SHA256:XXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXX"
)

// contractServer serves the real bastion routes to the bastion's principal
// holding every one of its capabilities, as the bastion's token does.
func contractServer(t *testing.T, bastion *fakeBastion, keys *fakeKeyList) *cpclient.Client {
	t.Helper()
	return contractServerWith(t, bastion, keys, &fakeDenyList{})
}

func contractServerWith(t *testing.T, bastion *fakeBastion, keys *fakeKeyList, deny *fakeDenyList) *cpclient.Client {
	t.Helper()
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := auth.SetUser(req.Context(), &domain.User{ID: "svc-bastion", Username: domain.SSHBastionPrincipal, Active: true, Kind: domain.UserKindService})
			ctx = auth.SetToken(ctx, &domain.AccessToken{Name: domain.SSHBastionPrincipal,
				Permissions: []string{bastionCapAuthorize, bastionCapRecheck, bastionCapReport, "sshbastion:keys:read", "sshbastion:denylist:read"}})
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	NewSSHBastionHandler(bastion).Routes(r)
	NewSSHBastionKeysHandler(keys).Routes(r)
	NewSSHBastionDenyListHandler(deny).Routes(r)
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	client, err := cpclient.New(cpclient.Config{BaseURL: srv.URL, Token: func() (string, error) { return "token", nil }})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// The bastion's client and the control plane's routes agree on every field.
func TestSSHBastionClientContract_Authorize(t *testing.T) {
	bastion := &fakeBastion{answer: sshtunnel.Opened{SessionID: bastionSession, SSHDecision: domain.SSHDecision{Allow: true,
		ProjectID: "proj-aaaaaaaaaa", Engine: domain.SSHEnginePostgres, InternalHost: "pg-rw.ns.svc.cluster.local", InternalPort: 5432,
		KeyID: contractKeyID, UserID: "user-1"}}}
	client := contractServer(t, bastion, &fakeKeyList{})
	open := sshbastion.AuthorizeRequest{KeyID: contractKeyID, Host: "proj-aaaaaaaaaa.db.example.test", Port: 5432, ClientIP: "203.0.113.7"}
	grant, err := client.Authorize(context.Background(), open)
	if err != nil {
		t.Fatalf("Authorize: %v", err)
	}
	want := sshbastion.Grant{Allow: true, SessionID: bastionSession, UserID: "user-1", ProjectID: "proj-aaaaaaaaaa", Engine: "postgres",
		InternalHost: "pg-rw.ns.svc.cluster.local", InternalPort: 5432}
	if grant != want {
		t.Fatalf("grant %+v, want %+v", grant, want)
	}
	if bastion.opened.KeyID != open.KeyID || bastion.opened.Host != open.Host || bastion.opened.Port != open.Port || bastion.opened.ClientIP != open.ClientIP {
		t.Fatalf("the control plane read %+v", bastion.opened)
	}
}

func TestSSHBastionClientContract_RecheckAndReport(t *testing.T) {
	bastion := &fakeBastion{closeIDs: []string{bastionSession}}
	client := contractServer(t, bastion, &fakeKeyList{})
	closeIDs, err := client.Recheck(context.Background(), []string{bastionSession})
	if err != nil || len(closeIDs) != 1 || closeIDs[0] != bastionSession {
		t.Fatalf("Recheck = %v, %v", closeIDs, err)
	}
	if len(bastion.rechecks) != 1 || bastion.rechecks[0] != bastionSession {
		t.Fatalf("the control plane read %v", bastion.rechecks)
	}
	bastion.closeIDs = nil
	if _, err := client.Recheck(context.Background(), []string{bastionSession}); err != nil {
		t.Fatalf("Recheck with nothing to close: %v", err)
	}
	err = client.SendCloses(context.Background(), []sshbastion.CloseReport{{SessionID: bastionSession, BytesIn: 3, BytesOut: 4, Reason: "closed"}})
	if err != nil {
		t.Fatalf("SendCloses: %v", err)
	}
	got := bastion.report.Closes
	if len(got) != 1 || got[0] != (sshtunnel.Close{SessionID: bastionSession, BytesIn: 3, BytesOut: 4, Reason: "closed"}) {
		t.Fatalf("the control plane read %+v", bastion.report)
	}
}

func TestSSHBastionClientContract_KeyList(t *testing.T) {
	expires := time.Now().Add(time.Hour).UTC()
	keys := &fakeKeyList{list: sshkeys.KeyList{Cursor: "812", Snapshot: true, Keys: []sshkeys.KeyChange{
		{ID: contractKeyID, Fingerprint: contractFingerprint, ExpiresAt: &expires},
	}}}
	cache := cpclient.NewKeyCache(contractServer(t, &fakeBastion{}, keys), cpclient.KeyCacheConfig{})
	if err := cache.Pull(context.Background()); err != nil {
		t.Fatalf("Pull: %v", err)
	}
	if id, ok := cache.KeyIDFor(contractFingerprint); !ok || id != contractKeyID {
		t.Fatalf("KeyIDFor = %q, %v", id, ok)
	}
	keys.list = sshkeys.KeyList{Cursor: "900", Keys: []sshkeys.KeyChange{{ID: contractKeyID, Fingerprint: contractFingerprint, Revoked: true}}}
	if err := cache.Pull(context.Background()); err != nil {
		t.Fatalf("Pull: %v", err)
	}
	if keys.after != "812" {
		t.Fatalf("the control plane read after=%q", keys.after)
	}
	if _, ok := cache.KeyIDFor(contractFingerprint); ok {
		t.Fatal("a revoked key still resolves")
	}
}

func TestSSHBastionClientContract_DenyList(t *testing.T) {
	until := time.Date(2026, 12, 12, 11, 0, 0, 0, time.UTC)
	deny := &fakeDenyList{list: sshtunnel.DenyList{Cursor: "77", Snapshot: true, Entries: []sshtunnel.DenyEntry{
		{CIDR: "203.0.113.7/32", ExpiresAt: until}, {CIDR: "2001:db8:1:2::/64", ExpiresAt: until},
	}}}
	client := contractServerWith(t, &fakeBastion{}, &fakeKeyList{}, deny)
	page, err := client.DenyAfter(context.Background(), "70")
	if err != nil {
		t.Fatalf("DenyAfter: %v", err)
	}
	if deny.after != "70" {
		t.Fatalf("the control plane read after=%q", deny.after)
	}
	if page.Cursor != "77" || !page.Snapshot || len(page.Entries) != 2 || page.Entries[1].CIDR != "2001:db8:1:2::/64" || !page.Entries[0].ExpiresAt.Equal(until) {
		t.Fatalf("page = %+v", page)
	}
	deny.list = sshtunnel.DenyList{Cursor: "78"}
	if page, err = client.DenyAfter(context.Background(), "77"); err != nil || page.Snapshot || len(page.Entries) != 0 {
		t.Fatalf("an empty change page = %+v, %v", page, err)
	}
}

func TestSSHBastionClientContract_Events(t *testing.T) {
	bastion := &fakeBastion{}
	client := contractServer(t, bastion, &fakeKeyList{})
	at := time.Now().UTC().Truncate(time.Minute)
	event := sshbastion.EventReport{At: at, Outcome: "key_churn", Reason: "churn", KeyID: contractKeyID, Fingerprint: contractFingerprint, ClientIP: "203.0.113.7", Count: 2}
	if err := client.SendEvents(context.Background(), []sshbastion.EventReport{event}); err != nil {
		t.Fatalf("SendEvents: %v", err)
	}
	got := bastion.report.Events
	want := sshtunnel.AuthEvent{At: at, Outcome: "key_churn", Reason: "churn", KeyID: contractKeyID, Fingerprint: contractFingerprint, ClientIP: "203.0.113.7", Count: 2}
	if len(got) != 1 || !got[0].At.Equal(want.At) || got[0].Outcome != want.Outcome || got[0].Reason != want.Reason || got[0].KeyID != want.KeyID ||
		got[0].Fingerprint != want.Fingerprint || got[0].ClientIP != want.ClientIP || got[0].Count != want.Count || len(bastion.report.Closes) != 0 {
		t.Fatalf("the control plane read %+v", bastion.report)
	}
}
