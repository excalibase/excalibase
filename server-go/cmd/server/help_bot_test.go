package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/helpbot"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
)

type matrixHelpBot struct{}

func (matrixHelpBot) Ask(context.Context, string, string) (helpbot.Answer, error) {
	return helpbot.Answer{Answered: true, Text: "yes", Sources: []helpbot.Source{}}, nil
}

func askStatus(router http.Handler, token string) int {
	req := httptest.NewRequest(http.MethodPost, "/api/help/ask", strings.NewReader(`{"question":"q"}`))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w.Code
}

func TestHelpAskTakesOnlyASignedInSession(t *testing.T) {
	router, who, admins := buildMatrix(t)
	for name, got := range map[string][2]int{
		"anonymous":     {askStatus(router, who[callerAnonymous]), http.StatusUnauthorized},
		"session":       {askStatus(router, who[callerDeveloper]), http.StatusOK},
		"bound key":     {askStatus(router, who[callerReadOnly]), http.StatusForbidden},
		"admin api key": {askStatus(router, admins[callerAdminWrite]), http.StatusForbidden},
		"admin session": {askStatus(router, admins[callerAdminSession]), http.StatusOK},
	} {
		if got[0] != got[1] {
			t.Errorf("%s: got %d, want %d", name, got[0], got[1])
		}
	}
}

func TestHelpAskIsNotMountedWithoutAKey(t *testing.T) {
	router, who, _ := buildMatrixWith(t, config.AppConfig{DeploymentMode: "selfhosted"}, func(deps *handlerDeps) {
		deps.helpBotHandler = nil
	})
	if got := askStatus(router, who[callerDeveloper]); got != http.StatusNotFound {
		t.Fatalf("got %d, want 404", got)
	}
}

func TestNewHelpBotHandlerFollowsTheKey(t *testing.T) {
	// Ended already, so nothing is read from the public site.
	ctx, stop := context.WithCancel(context.Background())
	stop()
	cfg := config.AppConfig{HelpBot: config.HelpBot{MonthlyUSD: 20, PerUserPerDay: 20}}
	if got := newHelpBotHandler(ctx, cfg, nil, nil, ratelimit.NewMemory()); got != nil {
		t.Fatal("a handler without a key")
	}
	cfg.HelpBot.APIKey = "test-key-not-real"
	if got := newHelpBotHandler(ctx, cfg, nil, nil, ratelimit.NewMemory()); got == nil {
		t.Fatal("no handler with a key")
	}
}

func TestConfigSaysWhetherTheHelpBotIsOn(t *testing.T) {
	read := func(cfg config.AppConfig) (bool, string) {
		w := httptest.NewRecorder()
		serveConfig(cfg, nil)(w, httptest.NewRequest(http.MethodGet, "/api/config", nil))
		var body struct {
			HelpBot bool `json:"helpBot"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body.HelpBot, w.Body.String()
	}
	if on, _ := read(config.AppConfig{}); on {
		t.Fatal("reported on without a key")
	}
	on, raw := read(config.AppConfig{HelpBot: config.HelpBot{APIKey: "test-key-not-real"}})
	if !on || strings.Contains(raw, "test-key-not-real") {
		t.Fatalf("want on and no key in the answer, got %s", raw)
	}
}

var _ handler.HelpAsker = matrixHelpBot{}
