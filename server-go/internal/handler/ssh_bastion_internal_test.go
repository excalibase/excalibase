package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/sshtunnel"
	"github.com/go-chi/chi/v5"
)

const (
	bastionCapAuthorize = "sshbastion:authorize"
	bastionCapRecheck   = "sshbastion:recheck"
	bastionCapReport    = "sshbastion:report"
	bastionSession      = "sshs_0123456789abcdef0123456789abcdef"
)

type fakeBastion struct {
	opened   service.SSHAuthorizeRequest
	answer   sshtunnel.Opened
	rechecks []string
	closeIDs []string
	err      error
	report   sshtunnel.Report
	dropped  int
}

func (f *fakeBastion) Open(_ context.Context, req service.SSHAuthorizeRequest) sshtunnel.Opened {
	f.opened = req
	return f.answer
}

func (f *fakeBastion) Recheck(_ context.Context, ids []string) ([]string, error) {
	f.rechecks = ids
	return f.closeIDs, f.err
}

func (f *fakeBastion) Report(_ context.Context, report sshtunnel.Report) (int, error) {
	f.report = report
	return f.dropped, f.err
}

// callBastion sends body to path as a service principal holding perms; nil
// perms is a signed-in session, and no user at all is anonymous.
func callBastion(t *testing.T, bastion *fakeBastion, path, body string, user bool, perms ...string) *httptest.ResponseRecorder {
	t.Helper()
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := req.Context()
			if user {
				ctx = auth.SetUser(ctx, &domain.User{ID: "svc-bastion", Username: domain.SSHBastionPrincipal, Role: "platform_admin", Active: true, Kind: domain.UserKindService})
				ctx = auth.SetToken(ctx, &domain.AccessToken{Name: "svc-ssh-bastion", Permissions: perms})
			}
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	NewSSHBastionHandler(bastion).Routes(r)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

// Each route admits exactly its own capability: holding another of the
// bastion's capabilities, or none, is refused before the call is read.
func TestSSHBastion_EachRouteAdmitsOnlyItsOwnCapability(t *testing.T) {
	routes := map[string]string{
		SSHBastionAuthorizePath: bastionCapAuthorize,
		SSHBastionRecheckPath:   bastionCapRecheck,
		SSHBastionReportPath:    bastionCapReport,
	}
	for path, own := range routes {
		checkOnlyOwnCapability(t, path, own)
	}
}

// checkOnlyOwnCapability calls path with its own capability, every other one,
// a session and no one.
func checkOnlyOwnCapability(t *testing.T, path, own string) {
	t.Helper()
	others := []string{bastionCapAuthorize, bastionCapRecheck, bastionCapReport, "s3gateway:serve", "sshbastion:authorize:x"}
	if rec := callBastion(t, &fakeBastion{}, path, `{}`, true, own); rec.Code == http.StatusForbidden || rec.Code == http.StatusUnauthorized {
		t.Errorf("%s with %s: %d", path, own, rec.Code)
	}
	for _, other := range others {
		if other == own {
			continue
		}
		bastion := &fakeBastion{}
		if rec := callBastion(t, bastion, path, `{"keyId":"k"}`, true, other); rec.Code != http.StatusForbidden || bastion.opened.KeyID != "" {
			t.Errorf("%s with %s: %d", path, other, rec.Code)
		}
	}
	if rec := callBastion(t, &fakeBastion{}, path, `{}`, true); rec.Code != http.StatusForbidden {
		t.Errorf("%s from a session: %d", path, rec.Code)
	}
	if rec := callBastion(t, &fakeBastion{}, path, `{}`, false); rec.Code != http.StatusUnauthorized {
		t.Errorf("%s anonymous: %d", path, rec.Code)
	}
}

func TestSSHBastionAuthorize_PassesTheCallAndAnswersTheDecision(t *testing.T) {
	bastion := &fakeBastion{answer: sshtunnel.Opened{SessionID: bastionSession, SSHDecision: domain.SSHDecision{Allow: true,
		ProjectID: "proj-aaaaaaaaaa", Engine: domain.SSHEnginePostgres, InternalHost: "pg-rw.ns.svc.cluster.local", InternalPort: 5432,
		KeyID: "sshk_1", UserID: "user-1", Fingerprint: "SHA256:x"}}}
	rec := callBastion(t, bastion, SSHBastionAuthorizePath,
		`{"keyId":"sshk_1","host":"proj-aaaaaaaaaa.db.example.test","port":5432,"clientIp":"203.0.113.7"}`, true, bastionCapAuthorize)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	want := service.SSHAuthorizeRequest{KeyID: "sshk_1", Host: "proj-aaaaaaaaaa.db.example.test", Port: 5432, ClientIP: "203.0.113.7"}
	if bastion.opened != want {
		t.Fatalf("asked %+v", bastion.opened)
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["allow"] != true || got["sessionId"] != bastionSession || got["internalHost"] != "pg-rw.ns.svc.cluster.local" ||
		got["internalPort"] != float64(5432) || got["projectId"] != "proj-aaaaaaaaaa" || got["engine"] != "postgres" || got["userId"] != "user-1" {
		t.Fatalf("answer %v", got)
	}
}

func TestSSHBastionAuthorize_ARefusalNamesOnlyTheReason(t *testing.T) {
	bastion := &fakeBastion{answer: sshtunnel.Opened{SSHDecision: domain.SSHDecision{Reason: domain.SSHDenyRateLimited, ProjectID: "proj-aaaaaaaaaa"}}}
	rec := callBastion(t, bastion, SSHBastionAuthorizePath, `{"keyId":"sshk_1","host":"h","port":5432,"clientIp":"203.0.113.7"}`, true, bastionCapAuthorize)
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if len(got) != 2 || got["allow"] != false || got["reason"] != "rate_limited" {
		t.Fatalf("a refusal carries only the reason: %v", got)
	}
}

func TestSSHBastion_RefusesAMalformedCall(t *testing.T) {
	cases := map[string]struct{ path, body, perm string }{
		"not json":         {SSHBastionAuthorizePath, `{`, bastionCapAuthorize},
		"unknown field":    {SSHBastionAuthorizePath, `{"keyId":"k","dial":"10.0.0.1"}`, bastionCapAuthorize},
		"too large":        {SSHBastionAuthorizePath, `{"host":"` + strings.Repeat("a", 70<<10) + `"}`, bastionCapAuthorize},
		"recheck not json": {SSHBastionRecheckPath, `[`, bastionCapRecheck},
		"report not json":  {SSHBastionReportPath, `nope`, bastionCapReport},
	}
	for name, c := range cases {
		bastion := &fakeBastion{}
		if rec := callBastion(t, bastion, c.path, c.body, true, c.perm); rec.Code != http.StatusBadRequest || bastion.opened.KeyID != "" {
			t.Errorf("%s: %d", name, rec.Code)
		}
	}
}

func TestSSHBastionRecheck_AnswersTheIDsToClose(t *testing.T) {
	bastion := &fakeBastion{closeIDs: []string{bastionSession}}
	rec := callBastion(t, bastion, SSHBastionRecheckPath, `{"sessionIds":["`+bastionSession+`","sshs_other"]}`, true, bastionCapRecheck)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"close":["`+bastionSession+`"]}` {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if len(bastion.rechecks) != 2 {
		t.Fatalf("rechecked %v", bastion.rechecks)
	}
	bastion = &fakeBastion{}
	if rec := callBastion(t, bastion, SSHBastionRecheckPath, `{"sessionIds":[]}`, true, bastionCapRecheck); rec.Body.String() != "{\"close\":[]}\n" {
		t.Fatalf("nothing to close is an empty list: %s", rec.Body)
	}
}

func TestSSHBastionRecheck_ABadCallIs400AndAFailedReadIs503(t *testing.T) {
	if rec := callBastion(t, &fakeBastion{err: sshtunnel.ErrBadRecheck}, SSHBastionRecheckPath, `{"sessionIds":["x"]}`, true, bastionCapRecheck); rec.Code != http.StatusBadRequest {
		t.Errorf("bad ids: %d", rec.Code)
	}
	if rec := callBastion(t, &fakeBastion{err: errors.New("db down")}, SSHBastionRecheckPath, `{"sessionIds":[]}`, true, bastionCapRecheck); rec.Code != http.StatusServiceUnavailable ||
		strings.Contains(rec.Body.String(), "db down") {
		t.Errorf("failed read: %d %s", rec.Code, rec.Body)
	}
}

func TestSSHBastionReport_PassesClosesAndEvents(t *testing.T) {
	bastion := &fakeBastion{dropped: 4}
	at := time.Date(2026, 12, 10, 8, 30, 0, 0, time.UTC)
	rec := callBastion(t, bastion, SSHBastionReportPath, `{"closes":[{"sessionId":"`+bastionSession+`","bytesIn":5,"bytesOut":6,"reason":"idle"}],`+
		`"events":[{"at":"2026-12-10T08:30:00Z","outcome":"auth_failed","reason":"bad_signature","keyId":"sshk_1","fingerprint":"SHA256:x","clientIp":"203.0.113.7","count":2}]}`,
		true, bastionCapReport)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"dropped":4}` {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	wantClose := sshtunnel.Close{SessionID: bastionSession, BytesIn: 5, BytesOut: 6, Reason: "idle"}
	wantEvent := sshtunnel.AuthEvent{At: at, Outcome: "auth_failed", Reason: "bad_signature", KeyID: "sshk_1", Fingerprint: "SHA256:x", ClientIP: "203.0.113.7", Count: 2}
	if len(bastion.report.Closes) != 1 || bastion.report.Closes[0] != wantClose || len(bastion.report.Events) != 1 ||
		!bastion.report.Events[0].At.Equal(at) || bastion.report.Events[0].Count != 2 || bastion.report.Events[0].KeyID != wantEvent.KeyID ||
		bastion.report.Events[0].ClientIP != wantEvent.ClientIP || bastion.report.Events[0].UserID != "" {
		t.Fatalf("report %+v", bastion.report)
	}
	if rec := callBastion(t, &fakeBastion{err: sshtunnel.ErrBadReport}, SSHBastionReportPath, `{}`, true, bastionCapReport); rec.Code != http.StatusBadRequest {
		t.Errorf("bad report: %d", rec.Code)
	}
	if rec := callBastion(t, &fakeBastion{err: errors.New("db down")}, SSHBastionReportPath, `{}`, true, bastionCapReport); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("failed write: %d", rec.Code)
	}
}
