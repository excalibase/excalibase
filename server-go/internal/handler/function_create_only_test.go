package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/go-chi/chi/v5"
)

// twoFunctionServers are two servers on one store, one runtime and one table of turns.
func twoFunctionServers(t *testing.T) (a, b chi.Router, store *edgefn.FunctionStore) {
	t.Helper()
	store = edgefn.NewFunctionStore(t.TempDir())
	runtime, _ := mockFnRuntime(t)
	turns := newFakeTurns()
	return functionServer(store, runtime.URL, turns), functionServer(store, runtime.URL, turns), store
}

func functionServerOn(t *testing.T, store edgefn.Store) chi.Router {
	t.Helper()
	runtime, _ := mockFnRuntime(t)
	return functionServer(store, runtime.URL, newFakeTurns())
}

func functionServer(store edgefn.Store, runtimeURL string, turns *fakeTurns) chi.Router {
	h := NewFunctionHandler(store, edgefn.NewSecretsStore(newFakeVault()), edgefn.NewRuntimeClient(runtimeURL, ""),
		&inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{"proj_p1": {ProjectID: "proj_p1", OrgID: "default"}}}, nil, testAPIBase)
	h.deploys = newTurnLocks(turns)
	r := chi.NewRouter()
	r.Post("/api/projects/{projectId}/functions", h.Create)
	return r
}

func sendFunction(router chi.Router, code, ifNoneMatch string) *httptest.ResponseRecorder {
	body := `{"id":"hello","name":"Hello","files":[{"path":"index.ts","content":"export default () => new Response('` + code + `')"}]}`
	r := httptest.NewRequest("POST", "/api/projects/proj_p1/functions", strings.NewReader(body))
	if ifNoneMatch != "" {
		r.Header.Set("If-None-Match", ifNoneMatch)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, r)
	return w
}

func storedCode(t *testing.T, store *edgefn.FunctionStore) string {
	t.Helper()
	fn, err := store.Get("proj_p1", "hello")
	if err != nil || fn == nil {
		t.Fatalf("stored function: %v %v", fn, err)
	}
	return fn.Files[0].Content
}

func TestCreateOnlyNeverReplacesAFunction(t *testing.T) {
	server, _, store := twoFunctionServers(t)
	if w := sendFunction(server, "first", "*"); w.Code != http.StatusCreated {
		t.Fatalf("a new name: %d %s", w.Code, w.Body)
	}
	w := sendFunction(server, "second", "*")
	if w.Code != http.StatusPreconditionFailed || !strings.Contains(w.Body.String(), codeFunctionExists) || !strings.Contains(w.Body.String(), "nothing was changed") {
		t.Fatalf("a name that is taken: %d %s", w.Code, w.Body)
	}
	if code := storedCode(t, store); !strings.Contains(code, "first") {
		t.Fatalf("the function was replaced: %s", code)
	}
}

// A caller that does not ask for it deploys as before, and reads which of the two it did; the old fields stay.
func TestADeploySaysWhetherItCreatedOrReplaced(t *testing.T) {
	server, _, store := twoFunctionServers(t)
	for i, want := range []string{"created", "replaced"} {
		w := sendFunction(server, want, "")
		var answer map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil || w.Code != http.StatusCreated {
			t.Fatalf("%s: %d %s", want, w.Code, w.Body)
		}
		if answer["outcome"] != want || answer["id"] != "hello" || answer["version"] != float64(i+1) || answer["files"] == nil {
			t.Errorf("%s: %v", want, answer)
		}
		if code := storedCode(t, store); !strings.Contains(code, want) {
			t.Errorf("%s: stored %s", want, code)
		}
	}
}

func TestOfTwoCreatesAtOnceOnTwoServersOneCreates(t *testing.T) {
	for range 10 {
		a, b, store := twoFunctionServers(t)
		answers := make([]*httptest.ResponseRecorder, 2)
		start := make(chan struct{})
		var both sync.WaitGroup
		for i, server := range []chi.Router{a, b} {
			both.Go(func() {
				<-start
				answers[i] = sendFunction(server, []string{"from-a", "from-b"}[i], "*")
			})
		}
		close(start)
		both.Wait()
		won := 0
		if answers[1].Code == http.StatusCreated {
			won = 1
		}
		if answers[won].Code != http.StatusCreated || answers[1-won].Code != http.StatusPreconditionFailed {
			t.Fatalf("answers %d %s and %d %s", answers[0].Code, answers[0].Body, answers[1].Code, answers[1].Body)
		}
		if code := storedCode(t, store); !strings.Contains(code, []string{"from-a", "from-b"}[won]) {
			t.Fatalf("server %d said created, stored is %s", won, code)
		}
	}
}

// unreadableRecord is a store whose record of the function cannot be read, as the platform's own store answers it.
type unreadableRecord struct{ edgefn.Store }

func (unreadableRecord) Get(string, string) (*edgefn.Function, error) {
	return nil, edgefn.ErrUnreadableRecord
}

// A function whose record cannot be read is there all the same: only a deploy that may replace does.
func TestCreateOnlyLeavesAnUnreadableFunctionAlone(t *testing.T) {
	store := edgefn.NewFunctionStore(t.TempDir())
	server := functionServerOn(t, store)
	sendFunction(server, "first", "")
	broken := functionServerOn(t, unreadableRecord{store})
	if w := sendFunction(broken, "second", "*"); w.Code != http.StatusPreconditionFailed {
		t.Fatalf("create only: %d %s", w.Code, w.Body)
	}
	if code := storedCode(t, store); !strings.Contains(code, "first") {
		t.Fatalf("the function was replaced: %s", code)
	}
	if w := sendFunction(broken, "second", ""); w.Code != http.StatusCreated || !strings.Contains(w.Body.String(), `"outcome":"replaced"`) {
		t.Fatalf("a plain deploy: %d %s", w.Code, w.Body)
	}
}
