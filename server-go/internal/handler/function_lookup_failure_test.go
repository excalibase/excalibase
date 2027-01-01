package handler

import (
	"context"
	"crypto/ecdsa"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/scheduler"
	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
)

// EXC-1368: a lookup that failed is not a lookup that found nothing. The function
// store here is the real Postgres one over a database that is down, hangs, or answers.

const (
	dbAnswers int32 = iota
	dbDown
	dbHangs
)

const answerWithin = 9 * time.Second

var neverAnswers = make(chan struct{})

type switchDB struct {
	state atomic.Int32
	docs  map[string]*edgefn.Function
}

func (d *switchDB) Connect(context.Context) (driver.Conn, error) { return switchConn{d}, nil }
func (d *switchDB) Driver() driver.Driver                        { return nil }

type switchConn struct{ db *switchDB }

func (switchConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not used") }
func (switchConn) Close() error                        { return nil }
func (switchConn) Begin() (driver.Tx, error)           { return nil, errors.New("not used") }

func (c switchConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	switch c.db.state.Load() {
	case dbDown:
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	case dbHangs:
		// As lib/pq does when a server stops talking: the deadline changes nothing.
		<-neverAnswers
		return nil, driver.ErrBadConn
	}
	listed := strings.Contains(query, "SELECT id, doc,")
	rows := &valueRows{cols: []string{"doc"}}
	if listed {
		rows.cols = []string{"id", "doc", "version", "created_at", "updated_at"}
	}
	if !strings.Contains(query, "FROM edge_functions") {
		return rows, nil
	}
	for id, fn := range c.db.docs {
		if len(args) == 2 && args[1].Value != id {
			continue
		}
		doc, err := json.Marshal(fn)
		if err != nil {
			return nil, err
		}
		row := []driver.Value{doc}
		if listed {
			row = []driver.Value{id, doc, int64(1), time.Now(), time.Now()}
		}
		rows.rows = append(rows.rows, row)
	}
	return rows, nil
}

type lookupRig struct {
	router *chi.Mux
	db     *switchDB
	h      *FunctionHandler
	token  string
	secret string
}

func lookupFunctions() map[string]*edgefn.Function {
	open := false
	fn := func(id string, edit func(*edgefn.Function)) *edgefn.Function {
		f := &edgefn.Function{ProjectID: audTestProject, ID: id, Name: id, Active: true,
			Files: []edgefn.File{{Path: testIndexTS, Content: testDefaultHandler}}}
		edit(f)
		return f
	}
	return map[string]*edgefn.Function{
		"open":   fn("open", func(f *edgefn.Function) { f.VerifyJwt = &open }),
		"secure": fn("secure", func(*edgefn.Function) {}),
		"hidden": fn("hidden", func(f *edgefn.Function) { f.IsInternal = true }),
		"act":    fn("act", func(f *edgefn.Function) { f.Kind, f.VerifyJwt = "httpAction", &open }),
		"router": fn("router", func(f *edgefn.Function) {
			f.Kind, f.VerifyJwt = "httpRouter", &open
			f.HttpRoutes = json.RawMessage(`[{"path":"/hook","method":"POST"}]`)
		}),
	}
}

func newLookupRig(t *testing.T) *lookupRig {
	t.Helper()
	v, priv := setupVaultWithSigningKey(t)
	fake := &switchDB{docs: lookupFunctions()}
	db := sql.OpenDB(fake)
	runtime, _ := capturingRuntime(t)
	h := NewFunctionHandler(edgefn.NewPostgresFunctionStore(db), edgefn.NewSecretsStore(v), edgefn.NewRuntimeClient(runtime.URL, ""),
		&inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{audTestProject: {ProjectID: audTestProject, OrgID: "default"}}}, nil, "")
	h.SetVault(v)
	h.SetAudienceRequirement(true, audTestPrefix)
	h.runtimeSecret = "master"
	r := chi.NewRouter()
	r.HandleFunc("/functions/v1/{projectId}/http/*", h.PublicHttpInvoke)
	r.HandleFunc(testPublicInvokeRoute, h.PublicInvoke)
	r.Post("/internal/invoke/{projectId}/{fnId}", h.InternalInvoke)
	r.Post("/studio/{projectId}/{fnId}/invoke", h.Invoke)
	claims := baseAudClaims()
	claims["aud"] = []string{audTestCorrect}
	return &lookupRig{router: r, db: fake, h: h, token: signES256(t, priv, claims),
		secret: edgefn.DeriveRuntimeSecret("master", audTestProject)}
}

type lookupWay struct {
	name, path     string
	token, runtime bool
}

var lookupWays = []lookupWay{
	{name: "public", path: "/functions/v1/P/open"},
	{name: "protected", path: "/functions/v1/P/secure", token: true},
	{name: "protected, anonymous", path: "/functions/v1/P/secure"},
	{name: "internal-only, by a stranger", path: "/functions/v1/P/hidden"},
	{name: "missing, by a stranger", path: "/functions/v1/P/nothing"},
	{name: "httpAction", path: "/functions/v1/P/http/act"},
	{name: "httpRouter route", path: "/functions/v1/P/http/hook"},
	{name: "ctx.run (internal)", path: "/internal/invoke/P/hidden", runtime: true},
	{name: "Studio and MCP test run", path: "/studio/P/open/invoke"},
}

// call sends one request and fails the test when no answer comes in time.
func (rig *lookupRig) call(t *testing.T, method string, way lookupWay, header map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, strings.Replace(way.path, "/P/", "/"+audTestProject+"/", 1), nil)
	if way.token {
		req.Header.Set("Authorization", sharedBearerPrefix+rig.token)
	}
	if way.runtime {
		req.Header.Set(runtimeTokenHeader, rig.secret)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		rig.router.ServeHTTP(w, req)
	}()
	select {
	case <-done:
		return w
	case <-time.After(answerWithin):
		t.Fatalf("%s: no answer within %s", way.name, answerWithin)
		return nil
	}
}

func assertNotJudged(t *testing.T, name string, w *httptest.ResponseRecorder) {
	t.Helper()
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("%s: got %d %q, want 503", name, w.Code, w.Body.String())
		return
	}
	if w.Header().Get("Retry-After") == "" {
		t.Errorf("%s: 503 without Retry-After", name)
	}
	for _, internal := range []string{"dial", "sql", "edge_functions", "refused", "vault", "postgres", "store"} {
		if strings.Contains(strings.ToLower(w.Body.String()), internal) {
			t.Errorf("%s: the answer names %q: %s", name, internal, w.Body.String())
		}
	}
}

func TestFunctionCalls_AFailedLookupIs503AndComesBack(t *testing.T) {
	rig := newLookupRig(t)
	rig.db.state.Store(dbDown)
	for _, way := range lookupWays {
		assertNotJudged(t, way.name, rig.call(t, http.MethodPost, way, nil))
	}
	rig.db.state.Store(dbAnswers)
	want := map[string]int{"protected, anonymous": 401, "internal-only, by a stranger": 401, "missing, by a stranger": 401}
	for _, way := range lookupWays {
		status := http.StatusOK
		if other, ok := want[way.name]; ok {
			status = other
		}
		if w := rig.call(t, http.MethodPost, way, nil); w.Code != status {
			t.Errorf("%s after the database returned: got %d %q, want %d", way.name, w.Code, w.Body.String(), status)
		}
	}
}

func TestFunctionCalls_AHungLookupIsAnswered503(t *testing.T) {
	shortLookups(t)
	rig := newLookupRig(t)
	rig.db.state.Store(dbHangs)
	for _, way := range lookupWays {
		t.Run(way.name, func(t *testing.T) {
			t.Parallel()
			assertNotJudged(t, way.name, rig.call(t, http.MethodPost, way, nil))
		})
	}
}

// A stranger must learn nothing from an outage either: every name reads alike.
func TestFunctionCalls_AnOutageDoesNotSayWhichFunctionsExist(t *testing.T) {
	rig := newLookupRig(t)
	rig.db.state.Store(dbDown)
	answers := map[string]bool{}
	for _, name := range []string{"open", "secure", "hidden", "nothing", "Not A Name!"} {
		w := rig.call(t, http.MethodPost, lookupWay{name: name, path: "/functions/v1/P/" + strings.ReplaceAll(name, " ", "%20")}, nil)
		if name != "Not A Name!" {
			answers[w.Body.String()+w.Header().Get("Retry-After")] = true
		} else if w.Code != http.StatusUnauthorized {
			t.Errorf("a name no function can have needs no lookup: got %d, want 401", w.Code)
		}
	}
	if len(answers) != 1 {
		t.Errorf("answers differ by name: %v", answers)
	}
}

type brokenKeys struct{ release chan struct{} }

func (b brokenKeys) Get(string) (map[string]string, error) {
	if b.release != nil {
		<-b.release
	}
	return nil, errors.New("dial tcp: connection refused")
}

func TestProtectedFunction_UnreadableSigningKeysAre503Not401(t *testing.T) {
	shortLookups(t)
	hang := make(chan struct{})
	t.Cleanup(func() { close(hang) })
	for name, keys := range map[string]brokenKeys{"error": {}, "hang": {release: hang}} {
		rig := newLookupRig(t)
		rig.h.verifyKeys.vault = keys
		for _, fn := range []string{"secure", "nothing"} {
			way := lookupWay{name: name + " " + fn, path: "/functions/v1/P/" + fn, token: true}
			assertNotJudged(t, way.name, rig.call(t, http.MethodPost, way, nil))
		}
	}
}

// A key made while the key store is unreadable is not a bad token.
func TestProtectedFunction_AnUnknownKeyIdWhileKeysCannotBeReadIs503(t *testing.T) {
	rig := newLookupRig(t)
	way := lookupWay{name: "rotated", path: "/functions/v1/P/secure", token: true}
	if w := rig.call(t, http.MethodPost, way, nil); w.Code != http.StatusOK {
		t.Fatalf("warm up: %d", w.Code)
	}
	rig.h.verifyKeys.vault = brokenKeys{}
	later := time.Now().Add(time.Minute)
	rig.h.verifyKeys.now = func() time.Time { return later }
	_, priv := setupVaultWithSigningKey(t)
	claims := baseAudClaims()
	claims["aud"] = []string{audTestCorrect}
	rotated := signES256WithKID(t, priv, claims, "a-key-made-just-now")
	way.token = false
	assertNotJudged(t, way.name, rig.call(t, http.MethodPost, way, map[string]string{"Authorization": sharedBearerPrefix + rotated}))
}

type brokenCors struct {
	fakeCorsStore
	hang bool
}

func (b *brokenCors) GetCorsOrigins(ctx context.Context, _ string) ([]string, error) {
	if b.hang {
		<-neverAnswers
	}
	return nil, errors.New("dial tcp: connection refused")
}

func TestFunctionPreflight_AnUnreadableAllowlistIs503Not403(t *testing.T) {
	shortLookups(t)
	for name, hang := range map[string]bool{"error": false, "hang": true} {
		rig := newLookupRig(t)
		rig.h.SetCorsStore(&brokenCors{hang: hang})
		origin := map[string]string{"Origin": corsStoreOrigin}
		for _, way := range []lookupWay{{name: name + " invoke", path: "/functions/v1/P/open"}, {name: name + " http", path: "/functions/v1/P/http/act"}} {
			assertNotJudged(t, way.name, rig.call(t, http.MethodOptions, way, origin))
			w := rig.call(t, http.MethodPost, way, origin)
			// A list that answers with an error still lets the call run; one nobody answers ends it,
			// or the next read would wait as long again.
			if hang {
				assertNotJudged(t, way.name, w)
			} else if w.Code != http.StatusOK {
				t.Errorf("%s: the call itself is still served without a grant, got %d", way.name, w.Code)
			}
		}
	}
}

type failingProjects struct {
	*inMemoryInstanceStore
	hang bool
}

func (f failingProjects) FindByProjectID(string) (*domain.DatabaseInstance, error) {
	return nil, errors.New("dial tcp: connection refused")
}

func (f failingProjects) FindByProjectIDContext(ctx context.Context, id string) (*domain.DatabaseInstance, error) {
	if f.hang {
		<-neverAnswers
	}
	return f.FindByProjectID(id)
}

func TestFunctionCalls_AFailedProjectReadIs503WithRetryAfter(t *testing.T) {
	shortLookups(t)
	for name, hang := range map[string]bool{"error": false, "hang": true} {
		rig := newLookupRig(t)
		rig.h.instanceStore = failingProjects{hang: hang}
		for _, way := range []lookupWay{lookupWays[0], lookupWays[7]} {
			assertNotJudged(t, name+" "+way.name, rig.call(t, http.MethodPost, way, nil))
		}
	}
}

// The runtime restarted and lost the function, and the database went away before
// it could be read again to load it: still "try again", not a 500.
func TestFunctionCalls_AFailedReloadAfterARuntimeRestartIs503(t *testing.T) {
	rig := newLookupRig(t)
	lost := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		rig.db.state.Store(dbDown)
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"function not deployed","code":"function_not_deployed"}`))
	}))
	t.Cleanup(lost.Close)
	rig.h.clients[sharedClientKey] = edgefn.NewRuntimeClient(lost.URL, "")
	assertNotJudged(t, "reload", rig.call(t, http.MethodPost, lookupWays[0], nil))
}

func TestSchedulerRegistry_ANameNoFunctionCanHaveIsAbsentNotAnError(t *testing.T) {
	rig := newLookupRig(t)
	rig.db.state.Store(dbDown)
	registry := rig.h.SchedulerFunctions()
	if known, err := registry.HasFunction(audTestProject, "Not A Name!"); known || err != nil {
		t.Errorf("got %v, %v", known, err)
	}
	if _, err := registry.HasFunction(audTestProject, "open"); err == nil {
		t.Error("a database that cannot answer must be an error, not an absent function")
	}
}

func signES256WithKID(t *testing.T, priv *ecdsa.PrivateKey, claims jwt.MapClaims, kid string) string {
	t.Helper()
	tok := jwt.NewWithClaims(jwt.SigningMethodES256, claims)
	tok.Header["kid"] = kid
	signed, err := tok.SignedString(priv)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	return signed
}

// A scheduled call whose reads fail was never sent, and says so to the worker.
func TestSchedulerInvoker_AFailedReadIsNotJudged(t *testing.T) {
	rig := newLookupRig(t)
	for name, guard := range map[string]*orgguard.Guard{
		"project row":  nil,
		"org standing": orgguard.New(failingProjects{}, func(context.Context) (map[string]bool, error) { return nil, nil }),
	} {
		rig.h.instanceStore = failingProjects{}
		rig.h.orgGuard = guard
		err := rig.h.SchedulerInvoker().Invoke(context.Background(), audTestProject, "open", "default", nil)
		if !errors.Is(err, scheduler.ErrNotJudged) {
			t.Errorf("%s: got %v, want not judged", name, err)
		}
	}
}

func TestFunctionCalls_AnUnreadableStandingIs503WithRetryAfter(t *testing.T) {
	shortLookups(t)
	rig := newLookupRig(t)
	rig.h.orgGuard = orgguard.New(failingProjects{hang: true}, func(context.Context) (map[string]bool, error) { return nil, nil })
	assertNotJudged(t, "standing", rig.call(t, http.MethodPost, lookupWays[0], nil))
}
