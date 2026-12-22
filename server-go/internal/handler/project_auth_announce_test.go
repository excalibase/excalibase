package handler

import (
	"errors"
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/go-chi/chi/v5"
)

// EXC-1112: auth and the engine cache /info and drop it on
// policies.<projectId>.changed. A write that changes /info and announces
// nothing keeps being served stale until the cache ages out.

type announceFixture struct {
	router    chi.Router
	handler   *ProvisioningHandler
	publisher *recordingPublisher
	// breakStore makes the write under test fail in its store.
	breakStore func()
}

// failingDeleteVault reads and writes but cannot delete.
type failingDeleteVault struct{ *fakeVault }

func (failingDeleteVault) Delete(string) error { return errors.New("vault unreachable") }

func announceOn(router chi.Router, h *ProvisioningHandler, breakStore func()) announceFixture {
	publisher := &recordingPublisher{}
	h.svc.SetProjectEventPublisher(publisher)
	return announceFixture{router: router, handler: h, publisher: publisher, breakStore: breakStore}
}

func hooksAnnounceFixture(t *testing.T) announceFixture {
	f := setupHooksHandler(t)
	f.hooks.secretSet[testOAuthProject] = true
	return announceOn(f.router, f.handler, func() { f.hooks.putErr = errors.New("db down") })
}

func providerAnnounceFixture(t *testing.T) announceFixture {
	f := setupOAuthHandler(t, true)
	return announceOn(f.router, f.handler, func() { f.providers.err = errors.New("db down") })
}

func signInAnnounceFixture(t *testing.T) announceFixture {
	f := setupSignInHandler(t)
	return announceOn(f.router, f.handler, func() { f.signIn.err = errors.New("db down") })
}

func mfaAnnounceFixture(t *testing.T) announceFixture {
	f := setupMFAHandler(t)
	return announceOn(f.router, f.handler, func() { f.signIn.err = errors.New("db down") })
}

func guestAnnounceFixture(t *testing.T) announceFixture {
	f := setupGuestHandler(t)
	return announceOn(f.router, f.handler, func() { f.signIn.err = errors.New("db down") })
}

func corsAnnounceFixture(t *testing.T) announceFixture {
	f := setupCorsHandler(t)
	f.cors.origins[testCorsProject] = []string{"https://old.example.com"}
	return announceOn(f.router, f.handler, func() { f.cors.err = errors.New("db down") })
}

type infoWrite struct {
	name      string
	setup     func(*testing.T) announceFixture
	method    string
	path      string
	body      any
	projectID string
}

func infoWrites() []infoWrite {
	const guestCaptcha = testOAuthSettings + "/guest-captcha"
	const cors = "/api/projects/" + testCorsProject + "/cors"
	hook := map[string]any{"enabled": true, "url": testHookURL}
	provider := map[string]any{"enabled": true, "clientId": "client-1", "clientSecret": "secret-1"}
	return []infoWrite{
		{"save a hook", hooksAnnounceFixture, http.MethodPut, testHookClaims, hook, testOAuthProject},
		{"delete the hook secret", hooksAnnounceFixture, http.MethodDelete, testHooksSecret, nil, testOAuthProject},
		{"save a provider", providerAnnounceFixture, http.MethodPut, testOAuthProviders + "/github", provider, testOAuthProject},
		{"delete a provider", providerAnnounceFixture, http.MethodDelete, testOAuthProviders + "/github", nil, testOAuthProject},
		{"save the sign-in settings", signInAnnounceFixture, http.MethodPut, testOAuthSettings, map[string]any{"siteUrl": "", "allowNewUsers": false}, testOAuthProject},
		{"switch MFA on", mfaAnnounceFixture, http.MethodPut, testMFA, map[string]any{"enabled": true}, testOAuthProject},
		{"switch MFA off", mfaAnnounceFixture, http.MethodPut, testMFA, map[string]any{"enabled": false}, testOAuthProject},
		{"save the guest captcha", guestAnnounceFixture, http.MethodPut, guestCaptcha, map[string]any{"secretKey": "0x4AAAAAAA-turnstile-secret"}, testOAuthProject},
		{"delete the guest captcha", guestAnnounceFixture, http.MethodDelete, guestCaptcha, nil, testOAuthProject},
		{"replace the CORS list", corsAnnounceFixture, http.MethodPut, cors, map[string]any{"allowedOrigins": []string{"https://a.example.com"}}, testCorsProject},
		{"add a CORS origin", corsAnnounceFixture, http.MethodPost, cors + "/origins", map[string]any{"origin": "https://a.example.com"}, testCorsProject},
		{"remove a CORS origin", corsAnnounceFixture, http.MethodDelete, cors + "/origins?origin=https%3A%2F%2Fold.example.com", nil, testCorsProject},
	}
}

func wantAuthInfoAnnouncement(t *testing.T, publisher *recordingPublisher, projectID string) {
	t.Helper()
	want := domain.PolicyChangeEvent{ProjectID: projectID, Kind: "project", Resource: "auth", Op: domain.OpChangeUpdate}
	if len(publisher.events) != 1 || publisher.events[0] != want {
		t.Fatalf("events = %+v, want exactly %+v", publisher.events, want)
	}
}

func TestAuthInfoWritesAnnounceAProjectChange(t *testing.T) {
	for _, write := range infoWrites() {
		t.Run(write.name, func(t *testing.T) {
			f := write.setup(t)
			if w := doJSON(f.router, write.method, write.path, write.body); w.Code != http.StatusOK {
				t.Fatalf("%s: %d %s", write.name, w.Code, w.Body.String())
			}
			wantAuthInfoAnnouncement(t, f.publisher, write.projectID)
		})
	}
}

func TestAFailedAuthInfoWriteAnnouncesNothing(t *testing.T) {
	for _, write := range infoWrites() {
		t.Run(write.name, func(t *testing.T) {
			f := write.setup(t)
			f.breakStore()
			if w := doJSON(f.router, write.method, write.path, write.body); w.Code < http.StatusInternalServerError {
				t.Fatalf("%s with a broken store: %d %s", write.name, w.Code, w.Body.String())
			}
			if len(f.publisher.events) != 0 {
				t.Fatalf("events = %+v, want none", f.publisher.events)
			}
		})
	}
}

// The row is already changed when the vault delete fails, so /info has changed.
func TestARowChangeIsAnnouncedWhenTheVaultDeleteFails(t *testing.T) {
	for _, write := range infoWrites() {
		switch write.name {
		case "delete the hook secret", "delete a provider", "delete the guest captcha":
		default:
			continue
		}
		t.Run(write.name, func(t *testing.T) {
			f := write.setup(t)
			f.handler.authOAuth.Secrets = failingDeleteVault{newFakeVault()}
			if w := doJSON(f.router, write.method, write.path, write.body); w.Code != http.StatusInternalServerError {
				t.Fatalf("%s: %d %s", write.name, w.Code, w.Body.String())
			}
			wantAuthInfoAnnouncement(t, f.publisher, write.projectID)
		})
	}
}

// An add or remove that changes nothing leaves /info as it was.
func TestACorsWriteThatChangesNothingAnnouncesNothing(t *testing.T) {
	const origins = "/api/projects/" + testCorsProject + "/cors/origins"
	f := corsAnnounceFixture(t)
	added := doJSON(f.router, http.MethodPost, origins, map[string]any{"origin": "https://old.example.com"})
	removed := doJSON(f.router, http.MethodDelete, origins+"?origin=https%3A%2F%2Fabsent.example.com", nil)
	if added.Code != http.StatusOK || removed.Code != http.StatusOK || len(f.publisher.events) != 0 {
		t.Fatalf("add %d, remove %d, events = %+v", added.Code, removed.Code, f.publisher.events)
	}
}
