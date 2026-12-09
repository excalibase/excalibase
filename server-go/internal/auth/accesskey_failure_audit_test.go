package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
)

type recordingSink struct {
	mu      sync.Mutex
	entries []domain.AuditEntry
	err     error
}

func (s *recordingSink) LogAudit(_ context.Context, e *domain.AuditEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	s.entries = append(s.entries, *e)
	return nil
}

func (s *recordingSink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.entries)
}

const testFailureWindow = time.Minute

func newAuditor(sink AuditSink, counter ratelimit.Counter, flagOn bool, perNetwork, overall int) *FailedKeyAuditor {
	var flags features.Flags = features.NewStatic()
	if flagOn {
		flags = features.NewStatic(features.AccessKeys)
	}
	return NewFailedKeyAuditor(sink, counter, flags, perNetwork, perNetwork, overall, testFailureWindow)
}

func serveAudited(lookup TokenLookup, auditor *FailedKeyAuditor, raw, remote string) *httptest.ResponseRecorder {
	h := ExtractAuthRecorded(lookup, nil, auditor)(RequireAuth(okHandler()))
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = remote + ":4000"
	req.Header.Set("Authorization", testTokenBearer+raw)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	auditor.Wait()
	return rec
}

func TestFailedKeyAuthIsAudited(t *testing.T) {
	lookup, key := newKeyFixture(t)
	other, _ := GenerateAccessKey()
	revoked, _ := GenerateAccessKey()
	lookup.keys[revoked.KeyID] = &domain.AccessToken{
		TokenHash: revoked.KeyID, KeyID: revoked.KeyID, UserID: "u1",
		SecretHash: HashAccessKeySecret(revoked.Secret), Status: domain.TokenStatusRevoked,
	}
	cases := map[string]struct{ raw, wantID, secret string }{
		"wrong secret": {key.KeyID + "." + other.Secret, key.KeyID, other.Secret},
		"unknown id":   {other.Raw, other.KeyID, other.Secret},
		"revoked key":  {revoked.Raw, revoked.KeyID, revoked.Secret},
		"malformed":    {AccessKeyPrefix + "garbage", "", "garbage"},
	}
	var shapes []string
	for name, c := range cases {
		sink := &recordingSink{}
		rec := serveAudited(lookup, newAuditor(sink, ratelimit.NewMemory(), true, 5, 50), c.raw, "203.0.113.7")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s answered %d", name, rec.Code)
		}
		if sink.count() != 1 {
			t.Fatalf("%s: %d audit entries, want 1", name, sink.count())
		}
		e := sink.entries[0]
		if e.Action != "token.auth_failed" || e.Resource != "access_token" || e.ResourceID != c.wantID || e.UserID != "" {
			t.Errorf("%s: entry = %+v", name, e)
		}
		if strings.Contains(fmt.Sprintf("%+v", e), c.secret) {
			t.Errorf("%s: the audit entry holds the presented secret", name)
		}
		shapes = append(shapes, e.Action+"|"+e.Resource+"|"+e.Details)
	}
	for _, shape := range shapes {
		if shape != shapes[0] {
			t.Fatalf("failure kinds are told apart in the audit: %q vs %q", shape, shapes[0])
		}
	}
}

func TestValidKeyIsNotAudited(t *testing.T) {
	lookup, key := newKeyFixture(t)
	sink := &recordingSink{}
	if rec := serveAudited(lookup, newAuditor(sink, ratelimit.NewMemory(), true, 5, 50), key.Raw, "203.0.113.7"); rec.Code != http.StatusOK {
		t.Fatalf("valid key answered %d", rec.Code)
	}
	if sink.count() != 0 {
		t.Fatalf("a valid key wrote %d audit entries", sink.count())
	}
}

func TestFailedKeyAuditIsBounded(t *testing.T) {
	lookup, _ := newKeyFixture(t)
	other, _ := GenerateAccessKey()

	one := &recordingSink{}
	oneNet := newAuditor(one, ratelimit.NewMemory(), true, 3, 50)
	for i := 0; i < 40; i++ {
		if rec := serveAudited(lookup, oneNet, other.Raw, "203.0.113.7"); rec.Code != http.StatusUnauthorized {
			t.Fatalf("flood answered %d", rec.Code)
		}
	}
	if one.count() != 3 {
		t.Fatalf("one network wrote %d entries, want its budget of 3", one.count())
	}

	many := &recordingSink{}
	manyNets := newAuditor(many, ratelimit.NewMemory(), true, 3, 10)
	for i := 0; i < 60; i++ {
		serveAudited(lookup, manyNets, other.Raw, fmt.Sprintf("198.51.100.%d", i+1))
	}
	if many.count() != 10 {
		t.Fatalf("many networks wrote %d entries, want the overall budget of 10", many.count())
	}
}

func TestFailedKeyAuditIsOffWithTheFlag(t *testing.T) {
	lookup, _ := newKeyFixture(t)
	other, _ := GenerateAccessKey()
	sink := &recordingSink{}
	if rec := serveAudited(lookup, newAuditor(sink, ratelimit.NewMemory(), false, 5, 50), other.Raw, "203.0.113.7"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("answered %d", rec.Code)
	}
	if sink.count() != 0 {
		t.Fatalf("flag off still wrote %d entries", sink.count())
	}
}

func TestFailedKeyAuditNeverChangesTheAnswer(t *testing.T) {
	lookup, _ := newKeyFixture(t)
	other, _ := GenerateAccessKey()
	broken := newAuditor(&recordingSink{err: errors.New("audit down")}, ratelimit.NewMemory(), true, 5, 50)
	if rec := serveAudited(lookup, broken, other.Raw, "203.0.113.7"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a failing audit store changed the answer to %d", rec.Code)
	}
	sink := &recordingSink{}
	uncountable := newAuditor(sink, brokenCounter{}, true, 5, 50)
	if rec := serveAudited(lookup, uncountable, other.Raw, "203.0.113.7"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a counter that is down changed the answer to %d", rec.Code)
	}
	if sink.count() != 0 {
		t.Fatal("an uncountable failure was audited without a bound")
	}
}

func TestLegacyTokenAnswersWithDeprecationHeader(t *testing.T) {
	legacy := &domain.AccessToken{TokenHash: "h", UserID: "u1"}
	cases := map[string]struct {
		token *domain.AccessToken
		want  bool
	}{
		"legacy token":  {legacy, true},
		"access key":    {&domain.AccessToken{KeyID: "EXCKA", UserID: "u1"}, false},
		"session":       {&domain.AccessToken{Scopes: ScopeSession, UserID: "u1"}, false},
		"service token": {&domain.AccessToken{Permissions: []string{"vault:read"}, UserID: "u1"}, false},
		"metrics key":   {&domain.AccessToken{Scopes: ScopeMetricsRead, UserID: "u1"}, false},
		"no credential": {nil, false},
	}
	for name, c := range cases {
		req := httptest.NewRequest("GET", "/", nil)
		if c.token != nil {
			req = req.WithContext(context.WithValue(req.Context(), tokenKey, c.token))
		}
		rec := httptest.NewRecorder()
		DeprecateLegacyTokens(okHandler()).ServeHTTP(rec, req)
		if got := rec.Header().Get("Deprecation") != ""; got != c.want {
			t.Errorf("%s: deprecation header present = %v, want %v", name, got, c.want)
		}
	}
}
