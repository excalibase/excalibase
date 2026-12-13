package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
)

type namedOrgStore struct {
	*inviteOrgStore
	org    *domain.Org
	orgErr error
}

func (s namedOrgStore) FindOrgByID(context.Context, string) (*domain.Org, error) {
	return s.org, s.orgErr
}

func syncInviteMailer(sender email.Sender) *OrgInviteMailer {
	m := NewOrgInviteMailer(sender, testStudioURL, "Excalibase")
	m.run = func(send func()) { send() }
	return m
}

func invitingRequest() *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/members", nil)
	return req.WithContext(auth.SetUser(req.Context(), &domain.User{ID: "u-admin", Email: "boss@acme.test", Role: "user"}))
}

func inviteWith(t *testing.T, mailer *OrgInviteMailer, store namedOrgStore) *httptest.ResponseRecorder {
	t.Helper()
	h := NewOrgHandler(store, nil)
	h.SetInviteMailer(mailer, nil)
	w := httptest.NewRecorder()
	h.createInviteLink(w, invitingRequest(), "org1", "new@x.test", "developer")
	return w
}

func TestInviteMailNamesTheOrgTheInviterAndTheAcceptLink(t *testing.T) {
	sender := &recordingSender{}
	store := namedOrgStore{inviteOrgStore: &inviteOrgStore{}, org: &domain.Org{ID: "org1", Name: "Acme Corp"}}
	w := inviteWith(t, syncInviteMailer(sender), store)

	if w.Code != http.StatusCreated || len(sender.sent) != 1 {
		t.Fatalf("status %d, %d mails", w.Code, len(sender.sent))
	}
	var resp struct {
		InviteLink string `json:"inviteLink"`
		Emailed    bool   `json:"emailed"`
	}
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Emailed {
		t.Error("the answer must say the invite was mailed")
	}
	token := mustQuery(t, resp.InviteLink, "invite")
	msg := sender.sent[0]
	if len(msg.To) != 1 || msg.To[0] != "new@x.test" {
		t.Errorf("to = %v", msg.To)
	}
	for _, want := range []string{"Acme Corp", "boss@acme.test", "developer", testStudioURL + "/register?invite=" + url.QueryEscape(token)} {
		if !strings.Contains(msg.TextBody, want) {
			t.Errorf("mail text lacks %q:\n%s", want, msg.TextBody)
		}
	}
	if !strings.Contains(msg.Subject, "Acme Corp") {
		t.Errorf("subject = %q", msg.Subject)
	}
	if !strings.Contains(msg.TextBody, "only the latest link works") || !strings.Contains(msg.HTMLBody, "only the latest link works") {
		t.Errorf("mail does not say a newer invite replaces it:\n%s", msg.TextBody)
	}
	if !strings.Contains(msg.TextBody, "7 days") {
		t.Errorf("mail does not name the %v expiry:\n%s", inviteTTL, msg.TextBody)
	}
}

func mustQuery(t *testing.T, link, key string) string {
	t.Helper()
	parsed, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	return parsed.Query().Get(key)
}

func TestInviteMailFailuresNeverFailTheInvite(t *testing.T) {
	store := namedOrgStore{inviteOrgStore: &inviteOrgStore{}, org: &domain.Org{ID: "org1", Name: "Acme"}}
	w := inviteWith(t, syncInviteMailer(&recordingSender{err: errors.New("provider down")}), store)
	if w.Code != http.StatusCreated || len(store.created) != 1 || !strings.Contains(w.Body.String(), `"inviteLink"`) {
		t.Fatalf("a mail failure must leave the invite and its link: %d %s", w.Code, w.Body.String())
	}
}

func TestInviteMailSkippedWhenTheOrgCannotBeRead(t *testing.T) {
	sender := &recordingSender{}
	store := namedOrgStore{inviteOrgStore: &inviteOrgStore{}, orgErr: errors.New("db down")}
	w := inviteWith(t, syncInviteMailer(sender), store)
	if w.Code != http.StatusCreated || len(sender.sent) != 0 || strings.Contains(w.Body.String(), `"emailed":true`) {
		t.Fatalf("status %d, %d mails, body %s", w.Code, len(sender.sent), w.Body.String())
	}
}

func TestInviteMailNeedsARealSenderAndAStudioOrigin(t *testing.T) {
	store := namedOrgStore{inviteOrgStore: &inviteOrgStore{}, org: &domain.Org{ID: "org1", Name: "Acme"}}
	for name, mailer := range map[string]*OrgInviteMailer{
		"no sender":     syncInviteMailer(email.NewNoopSender()),
		"no origin":     NewOrgInviteMailer(&recordingSender{}, "", "Excalibase"),
		"nil mailer":    nil,
		"not an origin": NewOrgInviteMailer(&recordingSender{}, "ftp://x", "Excalibase"),
	} {
		w := inviteWith(t, mailer, store)
		if w.Code != http.StatusCreated || strings.Contains(w.Body.String(), `"emailed":true`) {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	if (*OrgInviteMailer)(nil).Available() {
		t.Error("a nil mailer is available")
	}
}

func TestInviteMailIsSentOffTheRequest(t *testing.T) {
	sender := &recordingSender{}
	m := NewOrgInviteMailer(sender, testStudioURL, "")
	ran := make(chan struct{})
	m.run = func(send func()) { go func() { send(); close(ran) }() }
	store := namedOrgStore{inviteOrgStore: &inviteOrgStore{}, org: &domain.Org{ID: "org1", Name: "Acme"}}
	if w := inviteWith(t, m, store); w.Code != http.StatusCreated {
		t.Fatalf("got %d", w.Code)
	}
	<-ran
	sender.mu.Lock()
	defer sender.mu.Unlock()
	if len(sender.sent) != 1 || !strings.Contains(sender.sent[0].TextBody, "Excalibase") {
		t.Fatalf("sent %d, default product name missing", len(sender.sent))
	}
}
