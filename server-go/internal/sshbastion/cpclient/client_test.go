package cpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/sshbastion"
)

const (
	testToken     = "bastion-test"
	testKeyID     = "sshk_11111111111111111111111111111111"
	testSessionID = "sshs_0123456789abcdef0123456789abcdef"
	otherSession  = "sshs_ffffffffffffffffffffffffffffffff"
)

// controlPlane is a fake control plane: one answer per path, every request
// recorded.
type controlPlane struct {
	mu       sync.Mutex
	answers  map[string]http.HandlerFunc
	requests []recorded
}

type recorded struct {
	method, path, query, auth string
	body                      []byte
}

func newControlPlane(t *testing.T) (*controlPlane, *httptest.Server) {
	t.Helper()
	cp := &controlPlane{answers: map[string]http.HandlerFunc{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		cp.mu.Lock()
		cp.requests = append(cp.requests, recorded{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, auth: r.Header.Get("Authorization"), body: body})
		answer := cp.answers[r.URL.Path]
		cp.mu.Unlock()
		if answer == nil {
			http.NotFound(w, r)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		answer(w, r)
	}))
	t.Cleanup(srv.Close)
	return cp, srv
}

func (cp *controlPlane) answer(path string, handler http.HandlerFunc) {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.answers[path] = handler
}

func (cp *controlPlane) last(t *testing.T) recorded {
	t.Helper()
	cp.mu.Lock()
	defer cp.mu.Unlock()
	if len(cp.requests) == 0 {
		t.Fatal("the control plane was never called")
	}
	return cp.requests[len(cp.requests)-1]
}

func jsonAnswer(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func staticToken(token string) func() (string, error) {
	return func() (string, error) { return token, nil }
}

func newTestClient(t *testing.T, srv *httptest.Server, logs io.Writer) *Client {
	t.Helper()
	if logs == nil {
		logs = io.Discard
	}
	client, err := New(Config{BaseURL: srv.URL, Token: staticToken(testToken), Logger: slog.New(slog.NewTextHandler(logs, nil))})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return client
}

func TestNewRefusesABadConfig(t *testing.T) {
	cases := map[string]Config{
		"no url":     {Token: staticToken(testToken)},
		"not http":   {BaseURL: "ftp://cp:8081", Token: staticToken(testToken)},
		"no host":    {BaseURL: "http://", Token: staticToken(testToken)},
		"with creds": {BaseURL: "http://user:pw@cp:8081", Token: staticToken(testToken)},
		"no token":   {BaseURL: "http://cp:8081"},
	}
	for name, cfg := range cases {
		if _, err := New(cfg); err == nil {
			t.Errorf("%s: New accepted it", name)
		}
	}
	if _, err := New(Config{BaseURL: "http://cp:8081", Token: staticToken(testToken)}); err != nil {
		t.Fatalf("New refused a good config: %v", err)
	}
}

const allowBody = `{"allow":true,"sessionId":"` + testSessionID + `","projectId":"proj-abcdefghij","engine":"postgres",` +
	`"internalHost":"proj-abcdefghij-rw.proj-abcdefghij.svc","internalPort":5432,"keyId":"` + testKeyID + `","userId":"user-1"}`

var testOpen = sshbastion.AuthorizeRequest{KeyID: testKeyID, Host: "proj-abcdefghij.db.example.test", Port: 5432, ClientIP: "198.51.100.7"}

func TestAuthorizeSendsTheOpenWithTheTokenAndMapsTheGrant(t *testing.T) {
	cp, srv := newControlPlane(t)
	cp.answer(pathAuthorize, jsonAnswer(http.StatusOK, allowBody))
	grant, err := newTestClient(t, srv, nil).Authorize(context.Background(), testOpen)
	if err != nil {
		t.Fatalf("Authorize: %v", err)
	}
	want := sshbastion.Grant{Allow: true, SessionID: testSessionID, UserID: "user-1", ProjectID: "proj-abcdefghij", Engine: "postgres",
		InternalHost: "proj-abcdefghij-rw.proj-abcdefghij.svc", InternalPort: 5432}
	if grant != want {
		t.Fatalf("grant = %+v, want %+v", grant, want)
	}
	req := cp.last(t)
	if req.method != http.MethodPost || req.auth != "Bearer "+testToken {
		t.Fatalf("sent %s with auth %q", req.method, req.auth)
	}
	var sent map[string]any
	if err := json.Unmarshal(req.body, &sent); err != nil {
		t.Fatal(err)
	}
	if sent["keyId"] != testKeyID || sent["host"] != testOpen.Host || sent["port"] != float64(5432) || sent["clientIp"] != testOpen.ClientIP {
		t.Fatalf("sent %v", sent)
	}
}

func TestAuthorizeRefusalCarriesTheReasonOnly(t *testing.T) {
	cp, srv := newControlPlane(t)
	cp.answer(pathAuthorize, jsonAnswer(http.StatusOK, `{"allow":false,"reason":"forbidden","internalHost":"10.0.0.1","internalPort":5432}`))
	grant, err := newTestClient(t, srv, nil).Authorize(context.Background(), testOpen)
	if err != nil {
		t.Fatalf("Authorize: %v", err)
	}
	if grant.Allow || grant.Reason != "forbidden" || grant.InternalHost != "" || grant.InternalPort != 0 {
		t.Fatalf("grant = %+v", grant)
	}
}

// An allow for another key than the one asked about is not used: it keeps
// its session id, so the bastion releases the row, and no address.
func TestAuthorizeAllowForAnotherKeyIsNotUsable(t *testing.T) {
	cp, srv := newControlPlane(t)
	cp.answer(pathAuthorize, jsonAnswer(http.StatusOK, strings.Replace(allowBody, testKeyID, "sshk_ffffffffffffffffffffffffffffffff", 1)))
	grant, err := newTestClient(t, srv, nil).Authorize(context.Background(), testOpen)
	if err != nil {
		t.Fatalf("Authorize: %v", err)
	}
	if grant.InternalHost != "" || grant.InternalPort != 0 || grant.SessionID != testSessionID {
		t.Fatalf("grant = %+v", grant)
	}
}

// failingAnswers are every way the control plane can fail a call; each one
// must be an error, never a usable answer.
func failingAnswers(okBody string, limit int) map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{
		"500":           jsonAnswer(http.StatusInternalServerError, okBody),
		"503":           jsonAnswer(http.StatusServiceUnavailable, okBody),
		"403":           jsonAnswer(http.StatusForbidden, okBody),
		"404":           jsonAnswer(http.StatusNotFound, okBody),
		"302":           func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/elsewhere", http.StatusFound) },
		"204":           func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) },
		"not json":      jsonAnswer(http.StatusOK, "<html>proxy</html>"),
		"empty":         jsonAnswer(http.StatusOK, ""),
		"null":          jsonAnswer(http.StatusOK, "null"),
		"truncated":     jsonAnswer(http.StatusOK, okBody[:len(okBody)/2]),
		"trailing data": jsonAnswer(http.StatusOK, okBody+`{"allow":true}`),
		"too large":     jsonAnswer(http.StatusOK, okBody+strings.Repeat(" ", limit)),
		"slow": func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-time.After(2 * time.Second):
				_, _ = io.WriteString(w, okBody)
			case <-r.Context().Done():
			}
		},
	}
}

func assertFailsClosed(t *testing.T, path, okBody string, limit int, call func(*Client) error) {
	t.Helper()
	for name, answer := range failingAnswers(okBody, limit) {
		t.Run(name, func(t *testing.T) {
			cp, srv := newControlPlane(t)
			cp.answer(path, answer)
			cp.answer("/elsewhere", jsonAnswer(http.StatusOK, okBody))
			var logs bytes.Buffer
			client := newTestClient(t, srv, &logs)
			client.timeout = 300 * time.Millisecond
			err := call(client)
			if err == nil {
				t.Fatal("the call succeeded")
			}
			if strings.Contains(err.Error(), testToken) || strings.Contains(logs.String(), testToken) {
				t.Fatal("the token leaked into an error or a log")
			}
		})
	}
}

func TestAuthorizeFailsClosed(t *testing.T) {
	assertFailsClosed(t, pathAuthorize, allowBody, maxAuthorizeReply, func(c *Client) error {
		grant, err := c.Authorize(context.Background(), testOpen)
		if err == nil && grant.Allow {
			return nil
		}
		return errors.Join(err, errors.New("refused"))
	})
}

func TestEveryCallFailsClosedWithoutAToken(t *testing.T) {
	cp, srv := newControlPlane(t)
	cp.answer(pathAuthorize, jsonAnswer(http.StatusOK, allowBody))
	for name, token := range map[string]func() (string, error){
		"read error": func() (string, error) { return "", errors.New("no file") },
		"empty":      staticToken("  \n"),
		"two lines":  staticToken("a\nb"),
		"with error": func() (string, error) { return testToken, errors.New("stale file") },
	} {
		client, err := New(Config{BaseURL: srv.URL, Token: token})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.Authorize(context.Background(), testOpen); err == nil {
			t.Errorf("%s: authorized", name)
		}
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	if len(cp.requests) != 0 {
		t.Fatalf("%d calls went out without a token", len(cp.requests))
	}
}

func TestRecheckSendsTheIDsAndReturnsTheOnesToClose(t *testing.T) {
	cp, srv := newControlPlane(t)
	cp.answer(pathRecheck, jsonAnswer(http.StatusOK, `{"close":["`+otherSession+`"]}`))
	closeIDs, err := newTestClient(t, srv, nil).Recheck(context.Background(), []string{testSessionID, otherSession})
	if err != nil {
		t.Fatalf("Recheck: %v", err)
	}
	if len(closeIDs) != 1 || closeIDs[0] != otherSession {
		t.Fatalf("close = %v", closeIDs)
	}
	req := cp.last(t)
	if req.method != http.MethodPost || req.auth != "Bearer "+testToken ||
		string(req.body) != `{"sessionIds":["`+testSessionID+`","`+otherSession+`"]}` {
		t.Fatalf("sent %s %q auth %q", req.method, req.body, req.auth)
	}
}

func TestRecheckFailsClosed(t *testing.T) {
	okBody := `{"close":[]}`
	assertFailsClosed(t, pathRecheck, okBody, maxRecheckReply, func(c *Client) error {
		_, err := c.Recheck(context.Background(), []string{testSessionID})
		return err
	})
	for name, body := range map[string]string{
		"no close list": `{}`,
		"null list":     `{"close":null}`,
		"malformed id":  `{"close":["sshs_nope"]}`,
		"not a string":  `{"close":[1]}`,
	} {
		cp, srv := newControlPlane(t)
		cp.answer(pathRecheck, jsonAnswer(http.StatusOK, body))
		if _, err := newTestClient(t, srv, nil).Recheck(context.Background(), []string{testSessionID}); err == nil {
			t.Errorf("%s: recheck succeeded", name)
		}
	}
}

func TestSendClosesReportsEachClose(t *testing.T) {
	cp, srv := newControlPlane(t)
	cp.answer(pathReport, jsonAnswer(http.StatusOK, `{"dropped":0}`))
	closes := []sshbastion.CloseReport{{SessionID: testSessionID, BytesIn: 10, BytesOut: 20, Reason: "closed"}}
	if err := newTestClient(t, srv, nil).SendCloses(context.Background(), closes); err != nil {
		t.Fatalf("SendCloses: %v", err)
	}
	req := cp.last(t)
	want := `{"closes":[{"sessionId":"` + testSessionID + `","bytesIn":10,"bytesOut":20,"reason":"closed"}],"events":[]}`
	if req.method != http.MethodPost || req.auth != "Bearer "+testToken || string(req.body) != want {
		t.Fatalf("sent %s %s auth %q", req.method, req.body, req.auth)
	}
}

func TestSendClosesFailsClosed(t *testing.T) {
	closes := []sshbastion.CloseReport{{SessionID: testSessionID, Reason: "closed"}}
	assertFailsClosed(t, pathReport, `{"dropped":0}`, maxReportReply, func(c *Client) error {
		return c.SendCloses(context.Background(), closes)
	})
}

func writeTokenFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Go's default transport takes HTTP_PROXY from the environment; the token and the host key must only
// ever go straight to the control plane, so the built-in client carries no proxy at all.
func TestTheBuiltInClientNeverUsesAProxy(t *testing.T) {
	client, err := New(Config{BaseURL: "http://cp:8081", Token: staticToken(testToken)})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	transport, ok := client.http.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport = %T, want *http.Transport with no proxy", client.http.Transport)
	}
	if transport.Proxy != nil {
		t.Fatal("the control-plane transport has a proxy function")
	}
}
