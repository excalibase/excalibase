//go:build integration

package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/handler"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

// EXC-1368: a frozen Postgres keeps every connection open and answers nothing, and
// lib/pq ignores a context there. freezer is a relay that stops like that.

type freezer struct {
	mu       sync.Mutex
	thawed   *sync.Cond
	target   string
	left     int // messages still let through; negative: no limit
	frozen   bool
	listener net.Listener
}

func newFreezer(t *testing.T, dsn string) (*freezer, string) {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &freezer{target: u.Host, left: -1, listener: listener}
	f.thawed = sync.NewCond(&f.mu)
	t.Cleanup(func() { f.thaw(); _ = listener.Close() })
	go f.accept()
	u.Host = listener.Addr().String()
	return f, u.String()
}

func (f *freezer) accept() {
	for {
		client, err := f.listener.Accept()
		if err != nil {
			return
		}
		go func() {
			server, err := net.Dial("tcp", f.target)
			if err != nil {
				_ = client.Close()
				return
			}
			go f.relay(server, client, true)
			f.relay(client, server, false)
		}()
	}
}

func (f *freezer) relay(dst, src net.Conn, fromClient bool) {
	defer func() { _ = dst.Close(); _ = src.Close() }()
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			f.gate(fromClient)
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// gate holds a message while the database is frozen.
func (f *freezer) gate(fromClient bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if fromClient && f.left >= 0 {
		if f.left == 0 {
			f.frozen = true
		} else {
			f.left--
		}
	}
	for f.frozen {
		f.thawed.Wait()
	}
}

// freezeAfter lets n more messages through and then answers nothing.
func (f *freezer) freezeAfter(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.left, f.frozen = n, false
	if n == 0 {
		f.frozen = true
	}
}

// thaw reports whether the freeze had been reached.
func (f *freezer) thaw() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	was := f.frozen
	f.left, f.frozen = -1, false
	f.thawed.Broadcast()
	return was
}

type frozenWorld struct {
	dsn, runtimeURL                       string
	key, alias, session, accessKey, saKey string
}

// frozenSetup makes one project with a public function and an http action, and
// every kind of credential, directly on the database.
func frozenSetup(t *testing.T) frozenWorld {
	t.Helper()
	store, dsn := pgstore.NewWithURL(t)
	world := newPGWorldOn(t, store)
	owner := world.signUp("frozenowner")
	org := world.createOrg(owner, "frozenorg")
	p := world.project(owner, org, "frozenproj")
	for id, kind := range map[string]string{"open": "", "hook": "httpAction"} {
		doc := jsonOf(map[string]any{"id": id, "projectId": p.key, "kind": kind, "active": true, "verifyJwt": false,
			"files": []map[string]string{{"path": "index.ts", "content": "export default () => new Response()"}}})
		if _, err := store.DB().Exec(`INSERT INTO edge_functions(project_id,id,doc) VALUES($1,$2,$3)`, p.key, id, doc); err != nil {
			t.Fatal(err)
		}
	}
	runtime := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"status":200,"headers":{},"body":"ran"}`))
	}))
	t.Cleanup(runtime.Close)
	return frozenWorld{dsn: dsn, runtimeURL: runtime.URL, key: p.key, alias: p.alias, session: owner.session,
		accessKey: world.token(owner, map[string]any{"scopes": []string{"read", "write"}}),
		saKey:     frozenServiceAccountKey(t, store, org, owner.id)}
}

func frozenServiceAccountKey(t *testing.T, store *postgres.Store, org, owner string) string {
	t.Helper()
	ctx := credgen.Unchecked(context.Background())
	account, err := store.CreateServiceAccount(ctx, storage.ServiceAccountDraft{OrgID: org, Name: "frozen-bot", CreatedBy: owner})
	if err != nil {
		t.Fatal(err)
	}
	key, err := auth.GenerateServiceAccountKey()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateServiceAccountKey(ctx, storage.ServiceAccountKeyDraft{OrgID: org, ServiceAccountID: account.ID, CreatedBy: owner,
		KeyID: key.KeyID, SecretHash: auth.HashAccessKeySecret(key.Secret), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	return key.Raw
}

// router is a server with nothing cached, so every read of a call is made again.
func (fw frozenWorld) router(t *testing.T, store *postgres.Store) http.Handler {
	t.Helper()
	world := &pgWorld{t: t, store: store, persons: map[string]*pgPerson{}}
	deps := world.deps()
	functions := handler.NewFunctionHandler(edgefn.NewPostgresFunctionStore(store.DB()), nil,
		edgefn.NewRuntimeClient(fw.runtimeURL, ""), store, store, "")
	functions.SetK8sClient(nil, "", "frozen-runtime-secret")
	functions.SetOrgGuard(deps.orgGuard)
	deps.fnHandler = listingRevokedKeys(functions)
	deps.activity = custommw.ProjectActivity(service.NewActivityRecorder(service.ActivityRecorderConfig{Store: store, Window: time.Nanosecond}))
	router := buildRouter(config.AppConfig{DeploymentMode: "cloud", AppHostingEnabled: true}, store, store, deps)
	return custommw.MarkInternalListener(router)
}

type frozenWay struct {
	name, method, path, body string
	headers                  map[string]string
}

func (fw frozenWorld) ways() []frozenWay {
	bearer := func(token string) map[string]string {
		return map[string]string{"Authorization": "Bearer " + token}
	}
	public, run := "/functions/v1/"+fw.key+"/open", "/api/projects/"+fw.key+"/functions/open/invoke"
	mcpCallBody := jsonOf(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "invoke_function", "arguments": map[string]any{"project_id": fw.key, "function_id": "open"}}})
	mcp := bearer(fw.accessKey)
	mcp["Accept"] = "application/json, text/event-stream"
	return []frozenWay{
		{"public", "POST", public, "{}", nil},
		{"public by database id", "POST", "/functions/v1/" + fw.alias + "/open", "{}", nil},
		{"public from a browser", "POST", public, "{}", map[string]string{"Origin": "https://app.example.test"}},
		{"public with an access key", "POST", public, "{}", bearer(fw.accessKey)},
		{"public with a service account key", "POST", public, "{}", bearer(fw.saKey)},
		{"http action", "POST", "/functions/v1/" + fw.key + "/http/hook", "{}", nil},
		{"test run, session", "POST", run, "{}", bearer(fw.session)},
		{"test run, access key", "POST", run, "{}", bearer(fw.accessKey)},
		{"test run, service account key", "POST", run, "{}", bearer(fw.saKey)},
		{"function to function", "POST", "/internal/invoke/" + fw.key + "/open", "{}",
			map[string]string{"X-Excalibase-Runtime-Token": edgefn.DeriveRuntimeSecret("frozen-runtime-secret", fw.key)}},
		{"MCP invoke_function", "POST", "/mcp", mcpCallBody, mcp},
	}
}

// send serves one call and gives up waiting after limit.
func (way frozenWay) send(router http.Handler, limit time.Duration) (*httptest.ResponseRecorder, time.Duration, bool) {
	req := httptest.NewRequest(way.method, way.path, strings.NewReader(way.body))
	req.Header.Set("Content-Type", "application/json")
	for name, value := range way.headers {
		req.Header.Set(name, value)
	}
	recorder, done, begun := httptest.NewRecorder(), make(chan struct{}), time.Now()
	go func() { defer close(done); router.ServeHTTP(recorder, req) }()
	select {
	case <-done:
		return recorder, time.Since(begun), true
	case <-time.After(limit):
		return nil, limit, false
	}
}

const frozenAnswerLimit = 9 * time.Second

// Whatever message the database stops after, between two reads or in the middle of
// one, every way of calling a function is answered after one wait of 5 s, not two: 503 with
// Retry-After, or the answer it gives anyway when the call no longer needed it.
func TestAFrozenDatabaseNeverLeavesACallUnanswered(t *testing.T) {
	fw := frozenSetup(t)
	for _, way := range fw.ways() {
		t.Run(way.name, func(t *testing.T) {
			t.Parallel()
			relay, dsn := newFreezer(t, fw.dsn)
			store, err := postgres.New(dsn)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { relay.thaw(); _ = store.Close() })
			up, _, ok := way.send(fw.router(t, store), 20*time.Second)
			if !ok || up.Code >= 500 {
				t.Fatalf("with the database up: %v", up)
			}
			fw.sweep(t, relay, store, way, up.Code)
		})
	}
}

// sweep freezes after 0, 1, 2 … messages until a call is over before the freeze.
func (fw frozenWorld) sweep(t *testing.T, relay *freezer, store *postgres.Store, way frozenWay, upCode int) {
	t.Helper()
	for messages := 0; messages < 200; messages++ {
		router := fw.router(t, store)
		relay.freezeAfter(messages)
		got, took, answered := way.send(router, 3*frozenAnswerLimit)
		reached := relay.thaw()
		switch {
		case !answered:
			t.Errorf("frozen after %d messages: no answer in %s", messages, took)
		case took > frozenAnswerLimit:
			t.Errorf("frozen after %d messages: answered %d after %s", messages, got.Code, took.Round(100*time.Millisecond))
		case got.Code == http.StatusServiceUnavailable && got.Header().Get("Retry-After") == "":
			t.Errorf("frozen after %d messages: 503 without Retry-After: %s", messages, got.Body)
		case got.Code != http.StatusServiceUnavailable && got.Code != upCode && !isRateOrToolAnswer(way, got):
			t.Errorf("frozen after %d messages: %d %s, want 503 or %d", messages, got.Code, got.Body, upCode)
		case messages == 0 && got.Code != http.StatusServiceUnavailable:
			t.Errorf("frozen from the start: %d %s, want 503", got.Code, got.Body)
		}
		if !reached {
			return
		}
		time.Sleep(100 * time.Millisecond) // the reads left behind finish
	}
	t.Error("the call never got through in 200 messages")
}

// isRateOrToolAnswer is MCP's way to say a route answered 503: a tool error inside a 200.
func isRateOrToolAnswer(way frozenWay, got *httptest.ResponseRecorder) bool {
	return way.path == "/mcp" && got.Code == http.StatusOK
}

// A database that comes back while a call is waiting answers it.
func TestADatabaseThatThawsDuringACallAnswersIt(t *testing.T) {
	fw := frozenSetup(t)
	relay, dsn := newFreezer(t, fw.dsn)
	store, err := postgres.New(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { relay.thaw(); _ = store.Close() })
	for _, way := range fw.ways() {
		router := fw.router(t, store)
		relay.freezeAfter(0)
		thaw := time.AfterFunc(time.Second, func() { relay.thaw() })
		got, took, answered := way.send(router, frozenAnswerLimit)
		thaw.Stop()
		relay.thaw()
		if !answered || got.Code >= 500 {
			t.Errorf("%s: thawed after 1 s: answered=%v %v after %s", way.name, answered, got, took)
		}
	}
}
