package main

import (
	"encoding/json"
	"net/http"
	"sort"
	"testing"
)

func getJSON(t *testing.T, h *regressionHarness, path, token string) map[string]json.RawMessage {
	t.Helper()
	code, body := h.send(http.MethodGet, path, token, nil)
	if code != http.StatusOK {
		t.Fatalf("GET %s: %d %.80q", path, code, body)
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	return out
}

func keysOf(m map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func TestAnonymousConfigCarriesOnlyWhatSignInNeeds(t *testing.T) {
	h := newRegressionHarness(t)
	allowed := map[string]bool{"deploymentMode": true, "credits": true, "supportEmail": true, "features": true}
	anonymous := getJSON(t, h, "/api/config", "")
	for _, key := range keysOf(anonymous) {
		if !allowed[key] {
			t.Errorf("anonymous /api/config discloses %q", key)
		}
	}
	var flags map[string]bool
	if err := json.Unmarshal(anonymous["features"], &flags); err != nil {
		t.Fatal(err)
	}
	for name := range flags {
		if name != "accountdelete" && name != "studio_v2" {
			t.Errorf("anonymous /api/config discloses feature %q", name)
		}
	}

	signedIn := getJSON(t, h, "/api/config", h.who(t, principalOwner).token)
	for _, key := range []string{"appHosting", "apiUrl", "adminConsole", "standbyMaxMinutes", "features"} {
		if _, ok := signedIn[key]; !ok {
			t.Errorf("signed-in /api/config lost %q", key)
		}
	}
	var all map[string]bool
	if err := json.Unmarshal(signedIn["features"], &all); err != nil || len(all) <= 1 {
		t.Errorf("signed-in features shrank: %v %v", len(all), err)
	}
}

func TestAnonymousVaultStatusIsOnlySealStateAndUnsealKind(t *testing.T) {
	h := newRegressionHarness(t)
	anonymous := getJSON(t, h, "/api/vault/status", "")
	for _, key := range keysOf(anonymous) {
		if key != "initialized" && key != "sealed" && key != "unsealProvider" {
			t.Errorf("anonymous /api/vault/status discloses %q", key)
		}
	}
	for _, key := range []string{"initialized", "sealed", "unsealProvider"} {
		if _, ok := anonymous[key]; !ok {
			t.Errorf("anonymous /api/vault/status lost %q, which the bootstrap and the setup guard read", key)
		}
	}

	customer := getJSON(t, h, "/api/vault/status", h.who(t, principalOwner).token)
	for _, key := range keysOf(customer) {
		if key != "initialized" && key != "sealed" && key != "unsealProvider" {
			t.Errorf("a signed-in customer's /api/vault/status discloses %q", key)
		}
	}

	admin := getJSON(t, h, "/api/vault/status", h.who(t, "platformAdmin").token)
	for _, key := range []string{"threshold", "shares", "progress", "type", "kmsUnseal", "unsealProvider"} {
		if _, ok := admin[key]; !ok {
			t.Errorf("a platform admin's /api/vault/status lost %q", key)
		}
	}
}
