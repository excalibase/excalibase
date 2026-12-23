//go:build integration

package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// The storage addresses are reachable without a platform account (EXC-1209). Whoever may not read gets one
// answer on each of them: the same status, headers and body for a project that exists and one that does not,
// for a private bucket, a public one without the file, a bucket that does not exist and a link that is not good.

const nobodysProject = "proj-nobodyhere"

// storageTarget is one project and bucket a stranger may name.
type storageTarget struct{ name, project, bucket, bucketID string }

// storageCall is one way of asking: who, and with which query.
type storageCall struct{ name, token, query string }

func storageCalls(t *testing.T, own, theirs string) []storageCall {
	t.Helper()
	key := policySigningKey(t)
	expired := endUserToken(t, key, theirs, func(claims jwt.MapClaims) { claims["exp"] = time.Now().Add(-time.Hour).Unix() })
	calls := []storageCall{}
	for name, token := range map[string]string{"signed out": "", "junk token": "not-a-token",
		"app user of another project": endUserToken(t, key, own, nil), "expired token": expired} {
		for _, query := range []string{"", "?exp=1&sig=x", "?size=3&type=text/plain&exp=1&sig=x", "?size=2&type=application/json&exp=9999999999&sig=x"} {
			calls = append(calls, storageCall{name: name + " " + query, token: token, query: query})
		}
	}
	sort.Slice(calls, func(i, j int) bool { return calls[i].name < calls[j].name })
	return calls
}

// refusalSeen is an answer as the stranger can tell it apart from another.
func refusalSeen(answer *httptest.ResponseRecorder) string {
	var headers []string
	for name, values := range answer.Header() {
		if !slices.Contains([]string{"Date", "X-Request-Id", "X-Error-Ref"}, name) && !strings.HasPrefix(name, "X-Ratelimit") {
			headers = append(headers, name+": "+strings.Join(values, ", "))
		}
	}
	sort.Strings(headers)
	return fmt.Sprintf("%d %s %s", answer.Code, strings.TrimSpace(answer.Body.String()), strings.Join(headers, "; "))
}

func storagePath(pattern string, target storageTarget) string {
	return strings.NewReplacer("{projectId}", target.project, "{bucket}", target.bucket, "{bucketId}", target.bucketID,
		"{uploadId}", "3f0a1b2c-0000-4000-8000-000000000ad4", "*", "file.txt").Replace(pattern)
}

// storagePatterns is every storage address the router mounts, with the preflight of each.
func (w *guardWorld) storagePatterns() map[string][]string {
	patterns := map[string][]string{}
	for _, route := range w.routes() {
		if strings.HasPrefix(route.Pattern, "/storage/v1/") && !strings.HasPrefix(route.Pattern, "/storage/v1/object/held-backup/") {
			patterns[route.Pattern] = append(patterns[route.Pattern], route.Method)
		}
	}
	for pattern := range patterns {
		patterns[pattern] = append(patterns[pattern], http.MethodOptions, http.MethodHead)
	}
	return patterns
}

func (w *guardWorld) storageBucket(tenant *guardTenant, body string) (name, id string) {
	w.t.Helper()
	created := w.setup(tenant.owner.session, http.MethodPost, "/api/projects/"+tenant.postgres.key+"/storage/buckets", body, http.StatusCreated)
	return asString(created["name"]), asString(created["id"])
}

func TestAStorageRefusalIsTheSameWhateverExists(t *testing.T) {
	silenceRecovererStacks(t)
	w := newGuardWorld(t, "the guard runs offline")
	theirs, own := w.seedTenant("ada"), w.seedTenant("mallory")
	private, privateID := w.storageBucket(theirs, `{"name":"ada-private"}`)
	public, publicID := w.storageBucket(theirs, `{"name":"ada-public","public":true}`)
	targets := []storageTarget{
		{"a private bucket", theirs.postgres.key, private, privateID},
		{"a public bucket without the file", theirs.postgres.key, public, publicID},
		{"a missing bucket", theirs.postgres.key, "no-such-bucket", "3f0a1b2c-0000-4000-8000-000000000abd"},
		{"a missing project", nobodysProject, private, privateID},
	}
	patterns := w.storagePatterns()
	if len(patterns) < 8 {
		t.Fatalf("only %d storage addresses found", len(patterns))
	}
	calls := storageCalls(t, own.postgres.key, theirs.postgres.key)
	for pattern, methods := range patterns {
		for _, method := range methods {
			for _, call := range calls {
				assertOneStorageRefusal(t, w, method, pattern, call, targets)
			}
		}
	}
}

func assertOneStorageRefusal(t *testing.T, w *guardWorld, method, pattern string, call storageCall, targets []storageTarget) {
	t.Helper()
	first := ""
	for _, target := range targets {
		request := httptest.NewRequest(method, storagePath(pattern, target)+call.query, strings.NewReader("{}"))
		request.Header.Set("Content-Type", "application/json")
		if call.token != "" {
			request.Header.Set("Authorization", "Bearer "+call.token)
		}
		recorder := httptest.NewRecorder()
		w.router.ServeHTTP(recorder, request)
		seen := refusalSeen(recorder)
		for _, word := range []string{"parse/verify", "token contains", "jwt "} {
			if strings.Contains(seen, word) {
				t.Errorf("%s %s (%s): a library's words: %s", method, pattern, call.name, seen)
				return
			}
		}
		if first == "" {
			first = seen
			continue
		}
		if seen != first {
			t.Errorf("%s %s (%s) tells %q apart:\n  %s: %.200s\n  %s: %.200s", method, pattern, call.name, target.name, targets[0].name, first, target.name, seen)
			return
		}
	}
}

// oddNames are bucket and key segments no real bucket or object has, as they arrive in a path.
var oddNames = []string{"%00", "a%00b", "%ff", "%c0%af", strings.Repeat("a", 64), strings.Repeat("a", 2000), "..", "%2e%2e",
	"a%2Fb", "..%2F..%2Fx", "a..b", "Ada-Public", "-a-", "a%5Cb", "%20%20%20"}

// A name the database would choke on reads like any other wrong name: nothing about it depends on the project.
func TestAnOddStorageNameIsRefusedTheSameWhateverExists(t *testing.T) {
	silenceRecovererStacks(t)
	w := newGuardWorld(t, "the guard runs offline")
	theirs, own := w.seedTenant("ada"), w.seedTenant("mallory")
	public, publicID := w.storageBucket(theirs, `{"name":"ada-public","public":true}`)
	patterns := w.storagePatterns()
	stranger := endUserToken(t, policySigningKey(t), own.postgres.key, nil)
	calls := []storageCall{{name: "signed out"}, {name: "signed link", query: "?size=2&type=application/json&exp=9999999999&sig=x"},
		{name: "app user of another project", token: stranger}}
	var names [][2]string
	for _, odd := range oddNames {
		names = append(names, [2]string{odd, "file.txt"}, [2]string{public, odd}, [2]string{public, "dir/" + odd})
	}
	for pattern, methods := range patterns {
		for _, method := range methods {
			for _, call := range calls {
				for _, name := range names {
					filled := strings.Replace(pattern, "*", name[1], 1)
					assertOneStorageRefusal(t, w, method, filled, call, []storageTarget{
						{"an existing project, " + name[0] + " / " + name[1], theirs.postgres.key, name[0], publicID},
						{"a missing project", nobodysProject, name[0], publicID},
					})
				}
			}
			if t.Failed() {
				break
			}
		}
	}
}
