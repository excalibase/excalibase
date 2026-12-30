//go:build integration

package main

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

// driverText is what no answer may show: our database's address, or the driver's own words.
var driverText = regexp.MustCompile(`dial tcp|read tcp|write tcp|127\.0\.0\.1:\d|connection re|bad connection|pq: |SQLSTATE|sql: |"EOF"|broken pipe`)

const tryAgain = `"service temporarily unavailable; try again"`

func (w *pgWorld) answerOf(token, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	recorder := httptest.NewRecorder()
	w.router.ServeHTTP(recorder, req)
	return recorder
}

// brokenAnswer holds the answer to a request whose k-th statement was cut.
func brokenAnswer(t *testing.T, k int64, cut bool, healthy int, got *httptest.ResponseRecorder) {
	t.Helper()
	body := got.Body.String()
	if driverText.MatchString(body) {
		t.Errorf("cut at statement %d: %d shows the driver's text: %s", k, got.Code, body)
	}
	if !cut || (got.Code == healthy && got.Code < 300) {
		return
	}
	if got.Code != http.StatusServiceUnavailable || !strings.Contains(body, tryAgain) || got.Header().Get("Retry-After") == "" {
		t.Errorf("cut at statement %d: %d (Retry-After %q) %s", k, got.Code, got.Header().Get("Retry-After"), body)
	}
}

// EXC-1447: the platform's database is cut at every statement of a route. The answer is the healthy one
// (the statement was not needed) or "try again", and the next request is the normal one.
func TestADatabaseConnectionThatBreaksAnswersTryAgain(t *testing.T) {
	w, relay, token, org, first := studioWorld(t, 1)
	project := "/api/orgs/" + org + "/projects/" + first.key
	routes := []struct{ name, method, path, body string }{
		{"org members", http.MethodGet, "/api/orgs/" + org + "/members/", ""},
		{"org invites", http.MethodGet, "/api/orgs/" + org + "/invites", ""},
		{"project members", http.MethodGet, project + "/members/", ""},
		{"retained backups", http.MethodGet, "/api/orgs/" + org + "/retained-backups", ""},
		{"deletion protection", http.MethodPatch, "/api/provision/" + first.key + "/deletion-protection", `{"enabled":true}`},
		{"audit log", http.MethodPost, "/api/provision/" + first.key + "/audit/enable", `{"enabled":true,"settings":{"pgaudit.log":"ddl"}}`},
	}
	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {
			before := relay.Statements()
			healthy := w.answerOf(token, route.method, route.path, route.body)
			statements := relay.Statements() - before
			if statements == 0 || healthy.Code == http.StatusNotFound {
				t.Fatalf("the route reads nothing or is not there: %d %s", healthy.Code, healthy.Body)
			}
			t.Logf("healthy %d over %d statements: %.150s", healthy.Code, statements, healthy.Body)
			for k := int64(1); k <= statements; k++ {
				relay.CutAt(k)
				got := w.answerOf(token, route.method, route.path, route.body)
				cut := relay.Cut()
				relay.Heal()
				brokenAnswer(t, k, cut, healthy.Code, got)
			}
			if after := w.answerOf(token, route.method, route.path, route.body); after.Code != healthy.Code {
				t.Errorf("the request after: %d %s, healthy was %d", after.Code, after.Body, healthy.Code)
			}
		})
	}
}

// Somebody without rights learns nothing from a break, and what is missing stays missing.
func TestABrokenConnectionTellsAnOutsiderNothingAndMissingStaysNotFound(t *testing.T) {
	w, relay, token, org, first := studioWorld(t, 1)
	outsider := w.signUp("outsider")
	present, missing := "/api/orgs/"+org+"/projects/"+first.key+"/members/", "/api/orgs/"+org+"/projects/prj-nothere/members/"
	for k := int64(1); k <= 6; k++ {
		answers := []string{}
		for _, path := range []string{present, missing} {
			relay.CutAt(k)
			got := w.answerOf(outsider.session, http.MethodGet, path, "")
			relay.Heal()
			if (got.Code != http.StatusNotFound && got.Code != http.StatusServiceUnavailable) || driverText.MatchString(got.Body.String()) {
				t.Errorf("cut at %d, outsider on %s: %d %s", k, path, got.Code, got.Body)
			}
			answers = append(answers, got.Body.String())
		}
		// At the first statement neither has been looked up, so the two read the same.
		if k == 1 && answers[0] != answers[1] {
			t.Errorf("the first statement cut tells a present project from a missing one: %q / %q", answers[0], answers[1])
		}
	}
	for _, who := range []string{token, outsider.session} {
		if got := w.answerOf(who, http.MethodGet, missing, ""); got.Code != http.StatusNotFound {
			t.Errorf("a missing project on a healthy database: %d %s", got.Code, got.Body)
		}
	}
}

// EXC-1447: a platform database with no connection to give is "try again" too, and the next request works.
func TestARefusedPlatformConnectionAnswersTryAgain(t *testing.T) {
	w, relay, token, org, _ := studioWorld(t, 1)
	path := "/api/orgs/" + org + "/members/"
	relay.CutAt(1)
	_ = w.answerOf(token, http.MethodGet, path, "")
	// Still away: every new connection is refused.
	got := w.answerOf(token, http.MethodGet, path, "")
	if got.Code != http.StatusServiceUnavailable || !strings.Contains(got.Body.String(), tryAgain) || got.Header().Get("Retry-After") == "" {
		t.Errorf("database away: %d %s", got.Code, got.Body)
	}
	relay.Heal()
	if after := w.answerOf(token, http.MethodGet, path, ""); after.Code != http.StatusOK {
		t.Errorf("database back: %d %s", after.Code, after.Body)
	}
}
