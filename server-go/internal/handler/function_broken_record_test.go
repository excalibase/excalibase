package handler

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/scheduler"
	"github.com/go-chi/chi/v5"
)

// EXC-1385: one function record that cannot be read costs that function only.
// The store is the real Postgres one over a table held in memory.

const brokenProject = "proj_p1"

type recordDB struct {
	mu          sync.Mutex
	docs        map[string]string
	down, hangs bool
	noRoom      bool // every write is refused, as by a full disk
}

func (d *recordDB) Connect(context.Context) (driver.Conn, error) { return recordConn{d}, nil }
func (d *recordDB) Driver() driver.Driver                        { return nil }

func (d *recordDB) doc(id string) (string, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	doc, ok := d.docs[id]
	return doc, ok
}

type recordConn struct{ db *recordDB }

func (recordConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not used") }
func (recordConn) Close() error                        { return nil }
func (recordConn) Begin() (driver.Tx, error)           { return nil, errors.New("not used") }

func (c recordConn) away() error {
	c.db.mu.Lock()
	down, hangs := c.db.down, c.db.hangs
	c.db.mu.Unlock()
	if hangs {
		<-neverAnswers
	}
	if down {
		return &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	}
	return nil
}

func (c recordConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if err := c.away(); err != nil {
		return nil, err
	}
	c.db.mu.Lock()
	defer c.db.mu.Unlock()
	now := time.Now()
	switch {
	case strings.Contains(query, "INSERT INTO edge_functions"):
		if c.db.noRoom {
			return nil, errors.New("pq: could not extend file: No space left on device")
		}
		c.db.docs[args[1].Value.(string)] = string(args[3].Value.([]byte))
		return &valueRows{cols: []string{"version", "created_at"}, rows: [][]driver.Value{{int64(2), now}}}, nil
	case strings.Contains(query, "SELECT doc FROM edge_functions"):
		out := &valueRows{cols: []string{"doc"}}
		if doc, ok := c.db.docs[args[1].Value.(string)]; ok && args[0].Value == brokenProject {
			out.rows = [][]driver.Value{{[]byte(doc)}}
		}
		return out, nil
	case strings.Contains(query, "FROM edge_functions"):
		out := &valueRows{cols: []string{"id", "doc", "version", "created_at", "updated_at"}}
		ids := make([]string, 0, len(c.db.docs))
		for id := range c.db.docs {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			if args[0].Value == brokenProject {
				out.rows = append(out.rows, []driver.Value{id, []byte(c.db.docs[id]), int64(3), now, now})
			}
		}
		return out, nil
	}
	return &valueRows{cols: []string{"path", "content"}}, nil
}

func (c recordConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if err := c.away(); err != nil {
		return nil, err
	}
	c.db.mu.Lock()
	defer c.db.mu.Unlock()
	if c.db.noRoom {
		return nil, errors.New("pq: could not extend file: No space left on device")
	}
	switch {
	case strings.Contains(query, "DELETE FROM edge_functions"):
		delete(c.db.docs, args[1].Value.(string))
	case strings.Contains(query, "UPDATE edge_functions"):
		c.db.docs[args[1].Value.(string)] = string(args[2].Value.([]byte))
	}
	return driver.RowsAffected(1), nil
}

type valueRows struct {
	cols []string
	rows [][]driver.Value
}

func (r *valueRows) Columns() []string { return r.cols }
func (r *valueRows) Close() error      { return nil }
func (r *valueRows) Next(dest []driver.Value) error {
	if len(r.rows) == 0 {
		return io.EOF
	}
	copy(dest, r.rows[0])
	r.rows = r.rows[1:]
	return nil
}

type seenRuntime struct {
	mu     sync.Mutex
	calls  []string
	refuse bool
}

func (s *seenRuntime) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	s.calls = append(s.calls, r.Method+" "+r.URL.Path+" "+string(body))
	w.Header().Set(sharedContentType, sharedMIMEJSON)
	if s.refuse && r.Method == http.MethodDelete {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if s.refuse && r.URL.Path == "/deploy" {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"the module does not load"}`))
		return
	}
	if r.URL.Path == "/deploy" {
		w.WriteHeader(http.StatusCreated)
	}
	_, _ = w.Write([]byte(`{"status":200,"body":"{}","logs":[]}`))
}

// about lists the calls that name the function.
func (s *seenRuntime) about(id string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(s.calls), func(c string) bool { return !strings.Contains(c, brokenProject+"__"+id) })
}

type brokenRig struct {
	router  *chi.Mux
	db      *recordDB
	h       *FunctionHandler
	runtime *seenRuntime
}

func goodRecord(id string) string {
	doc, _ := json.Marshal(&edgefn.Function{ID: id, ProjectID: brokenProject, Name: id, Active: true, Version: 1,
		Files: []edgefn.File{{Path: testIndexTS, Content: testDefaultHandler}}})
	return string(doc)
}

// unreadableDocs are the ways a JSONB column can hold what no function decodes from.
var unreadableDocs = map[string]string{
	"wrong field type": `{"id":"bad","files":"none"}`,
	"bad time":         `{"id":"bad","createdAt":"yesterday"}`,
	"an array":         `[]`,
	"a string":         `"gone"`,
	"a number":         `7`,
	"null":             `null`,
	"empty object":     `{}`,
	"another's id":     `{"id":"other","files":[]}`,
}

func newBrokenRig(t *testing.T, docs map[string]string) *brokenRig {
	t.Helper()
	fake := &recordDB{docs: docs}
	db := sql.OpenDB(fake)
	seen := &seenRuntime{}
	runtime := httptest.NewServer(seen)
	t.Cleanup(runtime.Close)
	h := NewFunctionHandler(edgefn.NewPostgresFunctionStore(db), edgefn.NewSecretsStore(newFakeVault()), edgefn.NewRuntimeClient(runtime.URL, ""),
		&inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{brokenProject: {ProjectID: brokenProject, OrgID: "default"}}}, nil, testAPIBase)
	h.runtimeSecret = "master"
	r := chi.NewRouter()
	base := "/api/projects/{projectId}/functions"
	r.Get(base, h.List)
	r.Post(base, h.Create)
	r.Get(base+"/_metadata", h.ListExportMetadata)
	r.Get(base+"/{fnId}", h.Get)
	r.Delete(base+"/{fnId}", h.Delete)
	r.Get(base+"/{fnId}/logs", h.Logs)
	r.Post("/internal/runtime/functions/{fnId}/metadata", h.ReceiveExportMetadata)
	r.HandleFunc("/functions/v1/{projectId}/http/*", h.PublicHttpInvoke)
	r.HandleFunc(testPublicInvokeRoute, h.PublicInvoke)
	return &brokenRig{router: r, db: fake, h: h, runtime: seen}
}

func (rig *brokenRig) send(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, strings.Replace(path, "~", "/api/projects/"+brokenProject+"/functions", 1), strings.NewReader(body))
	req.Header.Set(runtimeTokenHeader, edgefn.DeriveRuntimeSecret("master", brokenProject))
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		rig.router.ServeHTTP(w, req)
	}()
	select {
	case <-done:
	case <-time.After(answerWithin):
		t.Fatalf("%s %s: no answer within %s", method, path, answerWithin)
	}
	for _, raw := range []string{"json:", "unmarshal", "Go struct", "cannot parse", "parsing time", "sql", "dial tcp", "No space left"} {
		if strings.Contains(w.Body.String(), raw) {
			t.Errorf("%s %s answers with %q: %s", method, path, raw, w.Body.String())
		}
	}
	return w
}

func (rig *brokenRig) list(t *testing.T) map[string]edgefn.Function {
	t.Helper()
	w := rig.send(t, http.MethodGet, "~", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list: %d %s", w.Code, w.Body.String())
	}
	var fns []edgefn.Function
	if err := json.Unmarshal(w.Body.Bytes(), &fns); err != nil {
		t.Fatal(err)
	}
	out := map[string]edgefn.Function{}
	for _, fn := range fns {
		if fn.Files == nil {
			t.Errorf("%s: files is null, the screens count them", fn.ID)
		}
		out[fn.ID] = fn
	}
	return out
}

func redeployOf(id string) string {
	doc, _ := json.Marshal(map[string]any{"id": id, "name": id, "broken": true,
		"files": []map[string]string{{"path": testIndexTS, "content": testDefaultHandler}}})
	return string(doc)
}

func TestBrokenFunction_TheListShowsItMarkedBesideTheOthers(t *testing.T) {
	for name, doc := range unreadableDocs {
		t.Run(name, func(t *testing.T) {
			rig := newBrokenRig(t, map[string]string{"a": goodRecord("a"), "bad": doc, "c": goodRecord("c"), "d": goodRecord("d")})
			fns := rig.list(t)
			assertOnlyMarked(t, fns, "bad")
			if bad := fns["bad"]; bad.Name != "bad" || bad.Version != 3 || bad.UpdatedAt.IsZero() || bad.ProjectID != brokenProject {
				t.Errorf("what the row still knows is lost: %+v", bad)
			}
			one := rig.send(t, http.MethodGet, "~/bad", "")
			if one.Code != http.StatusOK || !strings.Contains(one.Body.String(), `"broken":true`) {
				t.Errorf("read one: %d %s", one.Code, one.Body.String())
			}
		})
	}
}

// assertOnlyMarked wants all four listed and only the named one marked; "" is none.
func assertOnlyMarked(t *testing.T, fns map[string]edgefn.Function, broken string) {
	t.Helper()
	if len(fns) != 4 {
		t.Fatalf("listed %d of 4", len(fns))
	}
	for id, fn := range fns {
		if fn.Broken != (id == broken) {
			t.Errorf("%s: broken = %v", id, fn.Broken)
		}
	}
}

func TestBrokenFunction_AllAndManyBrokenAreStillListed(t *testing.T) {
	docs := map[string]string{}
	for i := range 500 {
		docs["f"+strings.Repeat("x", i%3)+string(rune('a'+i%26))+string(rune('a'+i/26))] = `[]`
	}
	rig := newBrokenRig(t, docs)
	if got := rig.list(t); len(got) != len(docs) {
		t.Fatalf("listed %d of %d", len(got), len(docs))
	}
	if got := newBrokenRig(t, map[string]string{}).list(t); len(got) != 0 {
		t.Fatalf("an empty project lists %v", got)
	}
}

func TestBrokenFunction_DeleteWorksAndASecondOneSaysNotFound(t *testing.T) {
	rig := newBrokenRig(t, map[string]string{"a": goodRecord("a"), "bad": `[]`})
	if w := rig.send(t, http.MethodDelete, "~/bad", ""); w.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", w.Code, w.Body.String())
	}
	if got := rig.runtime.about("bad"); len(got) != 1 || !strings.HasPrefix(got[0], "DELETE ") {
		t.Errorf("the runtime copy was not removed: %v", got)
	}
	if w := rig.send(t, http.MethodDelete, "~/bad", ""); w.Code != http.StatusNotFound {
		t.Errorf("second delete: %d %s", w.Code, w.Body.String())
	}
	if fns := rig.list(t); len(fns) != 1 || fns["a"].Broken {
		t.Errorf("left: %+v", fns)
	}
}

func TestBrokenFunction_TwoDeletesAtOnceEndDeleted(t *testing.T) {
	rig := newBrokenRig(t, map[string]string{"bad": `[]`})
	codes := make(chan int, 2)
	for range 2 {
		go func() { codes <- rig.send(t, http.MethodDelete, "~/bad", "").Code }()
	}
	got := []int{<-codes, <-codes}
	slices.Sort(got)
	if !slices.Equal(got, []int{http.StatusOK, http.StatusNotFound}) {
		t.Errorf("answered %v", got)
	}
}

func TestBrokenFunction_DeployOverItReadsHealthyAgain(t *testing.T) {
	rig := newBrokenRig(t, map[string]string{"bad": `{"files":1}`})
	if w := rig.send(t, http.MethodPost, "~", redeployOf("bad")); w.Code != http.StatusCreated {
		t.Fatalf("deploy: %d %s", w.Code, w.Body.String())
	}
	// The body said "broken": true; a caller cannot set it.
	if fn := rig.list(t)["bad"]; fn.Broken || len(fn.Files) != 1 {
		t.Errorf("after the deploy: %+v", fn)
	}
	if doc, _ := rig.db.doc("bad"); strings.Contains(doc, "broken") {
		t.Errorf("the mark was stored: %s", doc)
	}
}

func TestBrokenFunction_ARefusedDeployOverItLeavesItMarked(t *testing.T) {
	rig := newBrokenRig(t, map[string]string{"bad": `[]`})
	rig.runtime.refuse = true
	if w := rig.send(t, http.MethodPost, "~", redeployOf("bad")); w.Code != http.StatusBadRequest {
		t.Fatalf("deploy: %d %s", w.Code, w.Body.String())
	}
	if !rig.list(t)["bad"].Broken {
		t.Error("a refused deploy changed the record")
	}
}

func TestBrokenFunction_AFullDiskKeepsItAndSaysSo(t *testing.T) {
	rig := newBrokenRig(t, map[string]string{"bad": `[]`})
	rig.db.noRoom = true
	if w := rig.send(t, http.MethodDelete, "~/bad", ""); w.Code < http.StatusInternalServerError {
		t.Errorf("delete: %d %s", w.Code, w.Body.String())
	}
	if w := rig.send(t, http.MethodPost, "~", redeployOf("bad")); w.Code != http.StatusInternalServerError {
		t.Errorf("deploy: %d %s", w.Code, w.Body.String())
	}
	if !rig.list(t)["bad"].Broken {
		t.Error("the record is gone or changed")
	}
	// The delete that died half way is asked again.
	rig.db.noRoom = false
	if w := rig.send(t, http.MethodDelete, "~/bad", ""); w.Code != http.StatusOK {
		t.Errorf("delete again: %d %s", w.Code, w.Body.String())
	}
}

// A store that does not answer says nothing about a record: try again, never broken or gone.
func TestBrokenFunction_AStoreThatIsAwayIsTryAgain(t *testing.T) {
	ways := []struct{ method, path, body string }{
		{http.MethodGet, "~", ""},
		{http.MethodGet, "~/_metadata", ""},
		{http.MethodGet, "~/a", ""},
		{http.MethodGet, "~/a/logs", ""},
		{http.MethodDelete, "~/a", ""},
		{http.MethodPost, "~", redeployOf("a")},
		{http.MethodPost, "/internal/runtime/functions/a/metadata", `{"projectId":"proj_p1","exports":[]}`},
	}
	for _, way := range ways {
		t.Run("down "+way.method+" "+way.path, func(t *testing.T) {
			rig := newBrokenRig(t, map[string]string{"a": goodRecord("a")})
			rig.db.down = true
			w := rig.send(t, way.method, way.path, way.body)
			assertNotJudged(t, way.method+" "+way.path, w)
			if strings.Contains(w.Body.String(), "broken") {
				t.Errorf("called broken: %s", w.Body.String())
			}
			if _, kept := rig.db.doc("a"); !kept {
				t.Error("deleted while the store was away")
			}
		})
	}
}

func TestBrokenFunction_AHungStoreIsTryAgain(t *testing.T) {
	shortLookups(t)
	for _, way := range []struct{ method, path string }{{http.MethodGet, "~"}, {http.MethodGet, "~/a"}, {http.MethodDelete, "~/a"}} {
		t.Run(way.method+" "+way.path, func(t *testing.T) {
			t.Parallel()
			rig := newBrokenRig(t, map[string]string{"a": goodRecord("a")})
			rig.db.hangs = true
			assertNotJudged(t, way.path, rig.send(t, way.method, way.path, ""))
		})
	}
}

func TestBrokenFunction_AnotherProjectDoesNotSeeIt(t *testing.T) {
	rig := newBrokenRig(t, map[string]string{"bad": `[]`})
	other := "/api/projects/proj_p2/functions"
	if w := rig.send(t, http.MethodGet, other, ""); strings.Contains(w.Body.String(), "bad") {
		t.Errorf("listed elsewhere: %s", w.Body.String())
	}
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		if w := rig.send(t, method, other+"/bad", ""); w.Code != http.StatusNotFound {
			t.Errorf("%s from another project: %d", method, w.Code)
		}
	}
}

func TestBrokenFunction_LogsMetadataAndCodegenAnswerPlainly(t *testing.T) {
	rig := newBrokenRig(t, map[string]string{"a": goodRecord("a"), "bad": `[]`})
	if w := rig.send(t, http.MethodGet, "~/bad/logs", ""); w.Code != http.StatusOK {
		t.Errorf("logs: %d %s", w.Code, w.Body.String())
	}
	w := rig.send(t, http.MethodGet, "~/_metadata", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"id":"a"`) {
		t.Errorf("codegen: %d %s", w.Code, w.Body.String())
	}
	cb := rig.send(t, http.MethodPost, "/internal/runtime/functions/bad/metadata", `{"projectId":"proj_p1","exports":[]}`)
	assertNotJudged(t, "metadata callback", cb)
	if doc, _ := rig.db.doc("bad"); doc != `[]` {
		t.Errorf("the callback wrote over the record: %s", doc)
	}
}

// A secret change and a runtime restart redeploy what can be read and do not fail for what cannot: its loaded copy
// is removed, or other functions could go on calling it with the old secret.
func TestBrokenFunction_RedeployAndReplayPassItBy(t *testing.T) {
	rig := newBrokenRig(t, map[string]string{"a": goodRecord("a"), "bad": `[]`, "c": goodRecord("c")})
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	if err := rig.h.pushAllFunctions(req, brokenProject); err != nil {
		t.Fatalf("redeploy: %v", err)
	}
	if len(rig.runtime.about("a")) != 1 || len(rig.runtime.about("c")) != 1 {
		t.Errorf("runtime calls: %v", rig.runtime.calls)
	}
	if got := rig.runtime.about("bad"); len(got) != 1 || !strings.HasPrefix(got[0], "DELETE ") {
		t.Errorf("the copy with the old secret stays loaded: %v", got)
	}
	deploys, err := rig.h.ReplayDeploys(context.Background(), brokenProject)
	if err != nil || len(deploys) != 2 {
		t.Fatalf("replay: %d deploys, %v", len(deploys), err)
	}
	client, _ := rig.h.cachedClient(brokenProject)
	replay := rig.h.replayTarget(client)
	if err := replay.Deploy(context.Background(), edgefn.DeployRequest{ID: brokenProject + "__bad"}); err != nil {
		t.Errorf("a record that broke while the replay ran fails it: %v", err)
	}
}

func TestBrokenFunction_ACopyThatStaysLoadedIsNotAnAppliedChange(t *testing.T) {
	rig := newBrokenRig(t, map[string]string{"bad": `[]`})
	rig.runtime.refuse = true
	if err := rig.h.pushAllFunctions(httptest.NewRequest(http.MethodPost, "/", nil), brokenProject); err == nil {
		t.Error("the runtime kept the copy with the old secret, and the change was told as applied")
	}
}

func TestBrokenFunction_ARedeployFailsWhenTheStoreIsAway(t *testing.T) {
	rig := newBrokenRig(t, map[string]string{"a": goodRecord("a")})
	client, _ := rig.h.cachedClient(brokenProject)
	listed := &edgefn.Function{ProjectID: brokenProject, ID: "a"}
	rig.db.down = true
	if err := rig.h.pushStored(context.Background(), client, listed); err == nil {
		t.Error("a store that is away was taken for a record to pass by")
	}
}

func TestBrokenFunction_AnUnmatchedHttpPathIsTryAgainNotNotFound(t *testing.T) {
	act := `{"id":"act","projectId":"proj_p1","kind":"httpAction","verifyJwt":false,"active":true,"files":[{"path":"index.ts"}]}`
	rig := newBrokenRig(t, map[string]string{"act": act, "bad": `[]`})
	if w := rig.send(t, http.MethodPost, "/functions/v1/proj_p1/http/act", ""); w.Code != http.StatusOK {
		t.Errorf("the healthy route: %d %s", w.Code, w.Body.String())
	}
	assertNotJudged(t, "unmatched", rig.send(t, http.MethodPost, "/functions/v1/proj_p1/http/hook", ""))
}

// Running it is as before (EXC-1368): try again, never "not found", and nothing is sent to the runtime.
func TestBrokenFunction_ACallOrAScheduledRunDoesNotReachTheRuntime(t *testing.T) {
	rig := newBrokenRig(t, map[string]string{"bad": `[]`})
	assertNotJudged(t, "public call", rig.send(t, http.MethodPost, "/functions/v1/proj_p1/bad", ""))
	if _, err := rig.h.SchedulerFunctions().HasFunction(brokenProject, "bad"); !errors.Is(err, scheduler.ErrRecordUnreadable) {
		t.Errorf("a scheduled run: %v", err)
	}
	if got := rig.runtime.about("bad"); len(got) != 0 {
		t.Errorf("sent to the runtime: %v", got)
	}
}

// Its job names stay its own until it is deleted or deployed again.
func TestBrokenFunction_KeepsItsScheduledJobNames(t *testing.T) {
	rig := newBrokenRig(t, map[string]string{"bad": `[]`})
	gone := rig.h.cronOwnerGone(brokenProject)
	if is, err := gone("bad"); err != nil || is {
		t.Errorf("broken owner: gone=%v err=%v", is, err)
	}
	if is, err := gone("never"); err != nil || !is {
		t.Errorf("no owner: gone=%v err=%v", is, err)
	}
	rig.db.down = true
	if _, err := gone("bad"); err == nil {
		t.Error("a store that is away answers nothing about the owner")
	}
}
