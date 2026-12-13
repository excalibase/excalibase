package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/sshtunnel"
	"github.com/go-chi/chi/v5"
)

type fakeEvents struct {
	after   string
	maxWait time.Duration
	answer  sshtunnel.Batch
	err     error
}

func (f *fakeEvents) Wait(_ context.Context, after string, maxWait time.Duration) (sshtunnel.Batch, error) {
	f.after, f.maxWait = after, maxWait
	return f.answer, f.err
}

func getEvents(t *testing.T, events *fakeEvents, target string, user bool, perms ...string) *httptest.ResponseRecorder {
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
	NewSSHBastionHandler(&fakeBastion{}).WithEvents(events, 25*time.Second).Routes(r)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec
}

func TestSSHBastionEvents_AnswersTheClosuresAndTheNextCursor(t *testing.T) {
	events := &fakeEvents{answer: sshtunnel.Batch{Close: []string{bastionSession}, Cursor: "e1.4", Resync: false}}
	rec := getEvents(t, events, SSHBastionEventsPath+"?after=e1.3&wait=10", true, bastionCapRecheck)
	if rec.Code != http.StatusOK || rec.Body.String() != "{\"close\":[\""+bastionSession+"\"],\"cursor\":\"e1.4\",\"resync\":false}\n" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if events.after != "e1.3" || events.maxWait != 10*time.Second {
		t.Fatalf("asked after %q wait %v", events.after, events.maxWait)
	}
}

func TestSSHBastionEvents_ANothingToCloseAnswerIsAnEmptyListNotNull(t *testing.T) {
	rec := getEvents(t, &fakeEvents{answer: sshtunnel.Batch{Cursor: "e1.1", Resync: true}}, SSHBastionEventsPath, true, bastionCapRecheck)
	if !strings.Contains(rec.Body.String(), `"close":[]`) || !strings.Contains(rec.Body.String(), `"resync":true`) {
		t.Fatalf("%s", rec.Body)
	}
}

// The wait is the bastion's to ask for but never longer than the server allows, and never negative.
func TestSSHBastionEvents_TheWaitIsClampedToTheServersLimit(t *testing.T) {
	for target, want := range map[string]time.Duration{
		SSHBastionEventsPath:                25 * time.Second,
		SSHBastionEventsPath + "?wait=9999": 25 * time.Second,
		SSHBastionEventsPath + "?wait=-5":   25 * time.Second,
		SSHBastionEventsPath + "?wait=abc":  25 * time.Second,
		SSHBastionEventsPath + "?wait=0":    0,
		SSHBastionEventsPath + "?wait=3":    3 * time.Second,
	} {
		events := &fakeEvents{}
		getEvents(t, events, target, true, bastionCapRecheck)
		if events.maxWait != want {
			t.Errorf("%s waited %v, want %v", target, events.maxWait, want)
		}
	}
}

func TestSSHBastionEvents_AnOverlongCursorIsRefused(t *testing.T) {
	rec := getEvents(t, &fakeEvents{}, SSHBastionEventsPath+"?after="+strings.Repeat("a", 200), true, bastionCapRecheck)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("%d", rec.Code)
	}
}

// Only the recheck capability reaches it: opening a tunnel or reporting is not enough, and nor is a session or nobody.
func TestSSHBastionEvents_AdmitsOnlyTheRecheckCapability(t *testing.T) {
	for _, other := range []string{bastionCapAuthorize, bastionCapReport, "s3gateway:serve"} {
		if rec := getEvents(t, &fakeEvents{}, SSHBastionEventsPath, true, other); rec.Code != http.StatusForbidden {
			t.Errorf("%s: %d", other, rec.Code)
		}
	}
	if rec := getEvents(t, &fakeEvents{}, SSHBastionEventsPath, true); rec.Code != http.StatusForbidden {
		t.Errorf("a session: %d", rec.Code)
	}
	if rec := getEvents(t, &fakeEvents{}, SSHBastionEventsPath, false); rec.Code != http.StatusUnauthorized {
		t.Errorf("anonymous: %d", rec.Code)
	}
}

func TestSSHBastionEvents_IsNotMountedWithoutAnEventSource(t *testing.T) {
	r := chi.NewRouter()
	NewSSHBastionHandler(&fakeBastion{}).Routes(r)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, SSHBastionEventsPath, nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("%d", rec.Code)
	}
}

// A closure log that cannot be read is a plain 503 the bastion retries, with nothing of the cause.
func TestSSHBastionEvents_AnUnreadableLogIsAPlainServiceUnavailable(t *testing.T) {
	events := &fakeEvents{err: errors.New("pq: relation ssh_tunnel_closures does not exist")}
	rec := getEvents(t, events, SSHBastionEventsPath+"?after=100", true, bastionCapRecheck)
	if rec.Code != http.StatusServiceUnavailable || strings.Contains(rec.Body.String(), "ssh_tunnel_closures") || strings.Contains(rec.Body.String(), "cursor") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}
