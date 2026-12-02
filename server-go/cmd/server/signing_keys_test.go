package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func jwksServer(t *testing.T, bodies ...string) *httptest.Server {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		i := int(n.Add(1)-1) % len(bodies)
		_, _ = w.Write([]byte(bodies[i]))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAuthServesKeyNeedsEverySampleToListTheKid(t *testing.T) {
	has := `{"keys":[{"kid":"k1"}]}`
	lacks := `{"keys":[{"kid":"excalibase-auth-key"}]}`
	client := &http.Client{Timeout: time.Second}
	ctx := context.Background()
	if err := authServesKey(jwksServer(t, has).URL, client)(ctx, "k1"); err != nil {
		t.Fatalf("all pods serve it: %v", err)
	}
	if err := authServesKey(jwksServer(t, has, has, lacks).URL, client)(ctx, "k1"); err == nil {
		t.Fatal("one pod on the old version must block the step")
	}
	if err := authServesKey("", client)(ctx, "k1"); err == nil {
		t.Fatal("no auth URL must fail closed")
	}
	if err := authServesKey(jwksServer(t, `not json`).URL, client)(ctx, "k1"); err == nil {
		t.Fatal("an unreadable answer must fail closed")
	}
}
