package studiooauth

import (
	"context"
	"errors"
	"net/url"
	"testing"
)

const (
	adminBase   = "https://admin.example.com"
	adminID     = "admin-cid"
	adminSecret = "admin-csecret"
)

func newAdminService(t *testing.T, fake *fakeProvider, secrets mapSecrets, githubID, githubSecret string) (*Service, *memStates) {
	t.Helper()
	svc, states := newService(t, fake, secrets)
	svc.ConfigureAdmin(adminBase, githubID, githubSecret)
	return svc, states
}

func authorizeParams(t *testing.T, svc *Service, provider string, surface Surface) (url.Values, string) {
	t.Helper()
	redirect, state, err := svc.Start(context.Background(), provider, "", surface)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	u, _ := url.Parse(redirect)
	return u.Query(), state
}

func TestGoogleStartedOnTheAdminHostReturnsToTheAdminCallback(t *testing.T) {
	fake := newFakeProvider(t)
	svc, _ := newAdminService(t, fake, configured(), adminID, adminSecret)
	params, state := authorizeParams(t, svc, "google", SurfaceAdmin)
	if params.Get("redirect_uri") != adminBase+"/api/auth/oauth/google/callback" || params.Get("client_id") != "cid" {
		t.Fatalf("redirect_uri %q client %q", params.Get("redirect_uri"), params.Get("client_id"))
	}
	fake.challenge = params.Get("code_challenge")
	_, _, surface, err := svc.Finish(context.Background(), "google", state, state, "the-code")
	if err != nil || surface != SurfaceAdmin {
		t.Fatalf("surface %q err %v", surface, err)
	}
}

func TestAStudioStartFinishesOnStudioEvenWhenAnAdminHostIsConfigured(t *testing.T) {
	fake := newFakeProvider(t)
	svc, _ := newAdminService(t, fake, configured(), adminID, adminSecret)
	params, state := authorizeParams(t, svc, "google", SurfaceStudio)
	if params.Get("redirect_uri") != callbackBase+"/api/auth/oauth/google/callback" {
		t.Fatalf("redirect_uri %q", params.Get("redirect_uri"))
	}
	fake.challenge = params.Get("code_challenge")
	_, _, surface, err := svc.Finish(context.Background(), "google", state, state, "the-code")
	if err != nil || surface != SurfaceStudio {
		t.Fatalf("surface %q err %v", surface, err)
	}
}

func TestGitHubOnTheAdminHostUsesTheAdminOAuthApp(t *testing.T) {
	fake := newFakeProvider(t)
	fake.clientID, fake.clientSecret = adminID, adminSecret
	fake.githubMail = []map[string]any{{"email": "dev@example.com", "primary": true, "verified": true}}
	svc, _ := newAdminService(t, fake, configured(), adminID, adminSecret)
	params, state := authorizeParams(t, svc, "github", SurfaceAdmin)
	if params.Get("client_id") != adminID || params.Get("redirect_uri") != adminBase+"/api/auth/oauth/github/callback" {
		t.Fatalf("client %q redirect %q", params.Get("client_id"), params.Get("redirect_uri"))
	}
	fake.challenge = params.Get("code_challenge")
	if _, _, surface, err := svc.Finish(context.Background(), "github", state, state, "the-code"); err != nil || surface != SurfaceAdmin {
		t.Fatalf("surface %q err %v", surface, err)
	}
}

func TestGitHubOnTheAdminHostWithoutAnAdminAppIsRefusedNotRoutedToStudio(t *testing.T) {
	svc, _ := newAdminService(t, newFakeProvider(t), configured(), "", "")
	if _, _, err := svc.Start(context.Background(), "github", "", SurfaceAdmin); !errors.Is(err, ErrAdminGitHubNotConfigured) {
		t.Fatalf("got %v, want ErrAdminGitHubNotConfigured", err)
	}
	if got := svc.ConfiguredOn(SurfaceAdmin); len(got) != 1 || got[0] != "google" {
		t.Fatalf("admin host offers %v, want only google", got)
	}
}

func TestTheAdminHostIsRefusedWhenNoneIsConfigured(t *testing.T) {
	svc, _ := newService(t, newFakeProvider(t), configured())
	if _, _, err := svc.Start(context.Background(), "google", "", SurfaceAdmin); !errors.Is(err, ErrSurfaceNotConfigured) {
		t.Fatalf("got %v, want ErrSurfaceNotConfigured", err)
	}
	if got := svc.ConfiguredOn(SurfaceAdmin); len(got) != 0 {
		t.Fatalf("offers %v", got)
	}
}

func TestAnUnknownSurfaceIsRefusedAtStartAndAtFinish(t *testing.T) {
	fake := newFakeProvider(t)
	svc, states := newAdminService(t, fake, configured(), adminID, adminSecret)
	if _, _, err := svc.Start(context.Background(), "google", "", Surface("https://evil.example")); !errors.Is(err, ErrSurfaceNotConfigured) {
		t.Fatalf("start: %v", err)
	}
	_, state := authorizeParams(t, svc, "google", SurfaceStudio)
	for hash, held := range states.records {
		held.state.Surface = "https://evil.example"
		states.records[hash] = held
	}
	if _, _, _, err := svc.Finish(context.Background(), "google", state, state, "the-code"); !errors.Is(err, ErrStateInvalid) {
		t.Fatalf("finish with a tampered surface: %v", err)
	}
}

func TestAnAdminStateIsRefusedOnceTheAdminHostIsNoLongerConfigured(t *testing.T) {
	fake := newFakeProvider(t)
	svc, _ := newAdminService(t, fake, configured(), adminID, adminSecret)
	_, state := authorizeParams(t, svc, "google", SurfaceAdmin)
	svc.ConfigureAdmin("", "", "")
	if _, _, _, err := svc.Finish(context.Background(), "google", state, state, "the-code"); !errors.Is(err, ErrSurfaceNotConfigured) {
		t.Fatalf("got %v", err)
	}
}

func TestGitHubTurnedOffInTheVaultIsNotOfferedOrStartedOnTheAdminHost(t *testing.T) {
	secrets := configured()
	secrets["oauth/studio/github"]["enabled"] = "false"
	svc, _ := newAdminService(t, newFakeProvider(t), secrets, adminID, adminSecret)
	if got := svc.ConfiguredOn(SurfaceAdmin); len(got) != 1 || got[0] != "google" {
		t.Fatalf("admin host offers %v, want only google", got)
	}
	if _, _, err := svc.Start(context.Background(), "github", "", SurfaceAdmin); !errors.Is(err, ErrProviderNotConfigured) {
		t.Fatalf("got %v, want ErrProviderNotConfigured", err)
	}
}

func TestAProviderDisabledMidSignInRefusesTheAdminCallback(t *testing.T) {
	fake := newFakeProvider(t)
	fake.clientID, fake.clientSecret = adminID, adminSecret
	secrets := configured()
	svc, _ := newAdminService(t, fake, secrets, adminID, adminSecret)
	params, state := authorizeParams(t, svc, "github", SurfaceAdmin)
	fake.challenge = params.Get("code_challenge")
	secrets["oauth/studio/github"]["enabled"] = "false"
	if _, _, _, err := svc.Finish(context.Background(), "github", state, state, "the-code"); !errors.Is(err, ErrProviderNotConfigured) {
		t.Fatalf("got %v, want ErrProviderNotConfigured", err)
	}
}
