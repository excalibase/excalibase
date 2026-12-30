package main

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/clientaddr"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// signInServer serves the real router on a real socket, so read deadlines apply.
func signInServer(t *testing.T) *httptest.Server {
	t.Helper()
	instances := fakestore.NewInstances()
	platform := &fakePlatform{Orgs: fakestore.NewOrgs(), Tokens: fakestore.NewTokens()}
	deps := policyDeps(t, instances, platform, edgefn.NewFunctionStore(t.TempDir()))
	router := buildRouter(config.AppConfig{DeploymentMode: "cloud"}, platform, instances, deps)
	edge, err := clientaddr.ParseTrustedProxies("127.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(clientaddr.Middleware(edge)(router))
	t.Cleanup(srv.Close)
	return srv
}

// endlessSignIn sends a sign-in whose body never ends and returns the connection.
func endlessSignIn(t *testing.T, srv *httptest.Server, from string) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_, err = fmt.Fprintf(conn, "POST /api/auth/login HTTP/1.1\r\nHost: x\r\nX-Forwarded-For: %s\r\n"+
		"Content-Type: application/json\r\nContent-Length: 1000\r\n\r\n{\"username\":\"a", from)
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

// answeredWithin is the status the server answers on conn within limit, or 0.
func answeredWithin(conn net.Conn, limit time.Duration) int {
	_ = conn.SetReadDeadline(time.Now().Add(limit))
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		return 0
	}
	res.Body.Close()
	return res.StatusCode
}

// EXC-1419: bodies that never end are held for one address only up to its
// share, and each only until the time a sign-in body may take.
func TestSignInBodiesThatNeverEndAreBounded(t *testing.T) {
	srv := signInServer(t)
	started := time.Now()
	first := endlessSignIn(t, srv, "203.0.113.7")
	for range signInsInProgressPerAddress - 1 {
		endlessSignIn(t, srv, "203.0.113.7")
	}
	time.Sleep(500 * time.Millisecond)

	refused := endlessSignIn(t, srv, "203.0.113.7")
	if got := answeredWithin(refused, 3*time.Second); got != http.StatusServiceUnavailable {
		t.Fatalf("sign-in %d of one address answered %d, want 503 before its body", signInsInProgressPerAddress+1, got)
	}
	res := postSignIn(t, srv, "198.51.100.4")
	if res == http.StatusServiceUnavailable {
		t.Fatal("another address was refused for the first one's bodies")
	}
	if got := answeredWithin(first, signInBodyTime+3*time.Second); got != http.StatusBadRequest {
		t.Fatalf("an unfinished body answered %d, want 400", got)
	}
	if took := time.Since(started); took < signInBodyTime-time.Second {
		t.Fatalf("the body was ended after %s, before its time", took)
	}
	if got := postSignIn(t, srv, "203.0.113.7"); got == http.StatusServiceUnavailable {
		t.Fatal("the address got no place back")
	}
}

func postSignIn(t *testing.T, srv *httptest.Server, from string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/api/auth/login",
		strings.NewReader(`{"username":"nobody@example.test","password":"x"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Forwarded-For", from)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode
}

// The other routes without sign-in that decode a body had no size limit at all.
func TestPublicEmailRoutesRefuseAHugeBody(t *testing.T) {
	srv := signInServer(t)
	huge := `{"email":"` + strings.Repeat("a", int(custommw.AuthBodyLimit)) + `"}`
	for _, path := range []string{"/verify/confirm", "/verify/resend", "/reset/send", "/reset/confirm", "/reset/check"} {
		res, err := http.Post(srv.URL+"/api/email"+path, "application/json", strings.NewReader(huge))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusRequestEntityTooLarge {
			t.Errorf("%s answered %d, want 413", path, res.StatusCode)
		}
	}
}
