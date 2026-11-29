package readiness_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/readiness"
)

type fakeDB struct{ err error }

func (f fakeDB) PingContext(context.Context) error { return f.err }

type hangingDB struct{}

func (hangingDB) PingContext(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

type fakeVault struct {
	initialized bool
	sealed      bool
	err         error
}

func (f fakeVault) CheckInitialized() (bool, error) { return f.initialized, f.err }
func (f fakeVault) Sealed() bool                    { return f.sealed }

func serve(c *readiness.Checker) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	c.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	return rec
}

func TestReady_WhenDatabaseAnswersAndVaultIsOpen(t *testing.T) {
	c := readiness.New(fakeDB{}, fakeVault{initialized: true}, readiness.Options{})
	rec := serve(c)
	if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
		t.Fatalf("got %d %q, want 200 ok", rec.Code, rec.Body.String())
	}
}

func TestNotReady(t *testing.T) {
	cases := []struct {
		name    string
		checker func() *readiness.Checker
		reason  string
	}{
		{"database down", func() *readiness.Checker {
			return readiness.New(fakeDB{err: errors.New("boom password=hunter2")}, fakeVault{initialized: true}, readiness.Options{})
		}, "database unavailable"},
		{"database hangs", func() *readiness.Checker {
			return readiness.New(hangingDB{}, fakeVault{initialized: true}, readiness.Options{PingTimeout: 20 * time.Millisecond})
		}, "database unavailable"},
		{"vault sealed after init", func() *readiness.Checker {
			return readiness.New(fakeDB{}, fakeVault{initialized: true, sealed: true}, readiness.Options{})
		}, "vault sealed"},
		{"vault state unreadable", func() *readiness.Checker {
			return readiness.New(fakeDB{}, fakeVault{err: errors.New("read barrier: secret detail")}, readiness.Options{})
		}, "vault state unavailable"},
		{"draining", func() *readiness.Checker {
			c := readiness.New(fakeDB{}, fakeVault{initialized: true}, readiness.Options{})
			c.Drain()
			return c
		}, "draining"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := serve(tc.checker())
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, want 503", rec.Code)
			}
			if rec.Body.String() != tc.reason {
				t.Fatalf("body = %q, want %q", rec.Body.String(), tc.reason)
			}
			if strings.Contains(rec.Body.String(), "hunter2") || strings.Contains(rec.Body.String(), "secret detail") {
				t.Fatalf("body leaks an internal error: %q", rec.Body.String())
			}
		})
	}
}

func TestReady_WhenTheVaultIsNotInitializedYet(t *testing.T) {
	// First install: the bootstrap Job initializes the vault through the Service,
	// so a pod that is not ready here could never be reached to do it.
	c := readiness.New(fakeDB{}, fakeVault{initialized: false, sealed: true}, readiness.Options{})
	if rec := serve(c); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}

func TestReady_WhenSealedAndTheOperatorUnsealsByHand(t *testing.T) {
	// Manual unseal goes through the Service; a sealed pod must be reachable.
	c := readiness.New(fakeDB{}, fakeVault{initialized: true, sealed: true}, readiness.Options{SealedIsReady: true})
	if rec := serve(c); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}

func TestReady_WithoutALocalVault(t *testing.T) {
	c := readiness.New(fakeDB{}, nil, readiness.Options{})
	if rec := serve(c); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}

func TestDrain_StaysDrained(t *testing.T) {
	c := readiness.New(fakeDB{}, nil, readiness.Options{})
	c.Drain()
	c.Drain()
	if rec := serve(c); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
}
