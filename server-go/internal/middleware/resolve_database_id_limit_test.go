package middleware

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/excalibase/provisioning-poc/internal/dbid"
	"github.com/excalibase/provisioning-poc/internal/lookuplimit"
	"github.com/excalibase/provisioning-poc/internal/metrics"
)

// lookupClock is one fake clock shared by the resolver and the allowances.
type lookupClock struct {
	mu  sync.Mutex
	now time.Time
}

func newLookupClock() *lookupClock {
	return &lookupClock{now: time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)}
}

func (c *lookupClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *lookupClock) Add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// countingAliases is the alias table; each lookup may move the clock by step.
type countingAliases struct {
	mu    sync.Mutex
	keys  map[string]string
	calls map[string]int
	total int
	clock *lookupClock
	step  time.Duration
}

func newCountingAliases(clock *lookupClock, known int) *countingAliases {
	aliases := &countingAliases{keys: map[string]string{}, calls: map[string]int{}, clock: clock}
	for i := 0; i < known; i++ {
		aliases.keys[realID(i)] = realKey(i)
	}
	return aliases
}

func realID(i int) string  { return fmt.Sprintf("db-real%04d", i) }
func realKey(i int) string { return fmt.Sprintf("proj-real%04d", i) }

func (a *countingAliases) DatabaseKey(_ context.Context, alias string) (string, bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.total++
	a.calls[alias]++
	if a.step > 0 {
		a.clock.Add(a.step)
	}
	key, found := a.keys[alias]
	return key, found, nil
}

func (a *countingAliases) add(alias, key string) {
	a.mu.Lock()
	a.keys[alias] = key
	a.mu.Unlock()
}

func (a *countingAliases) lookups() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.total
}

func (a *countingAliases) list(_ context.Context, limit int) ([]dbid.Alias, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var listed []dbid.Alias
	for id, key := range a.keys {
		if len(listed) == limit {
			break
		}
		listed = append(listed, dbid.Alias{ID: id, Key: key})
	}
	return listed, nil
}

// limitedServer is the db- rewrite with its allowances in front of a handler that
// answers with the path it saw.
type limitedServer struct {
	clock    *lookupClock
	aliases  *countingAliases
	resolver *dbid.Resolver
	handler  http.Handler
}

func newLimitedServer(known int, hit time.Duration) *limitedServer {
	clock := newLookupClock()
	aliases := newCountingAliases(clock, known)
	resolver := dbid.NewResolver(aliases, dbid.Options{Hit: hit, Now: clock.Now})
	router := chi.NewRouter()
	router.Use(ResolveDatabaseID(resolver, lookuplimit.New(clock.Now)))
	router.HandleFunc("/*", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.URL.Path)
	})
	return &limitedServer{clock: clock, aliases: aliases, resolver: resolver, handler: router}
}

// send asks for target from address on the public listener, or on the internal one.
func (s *limitedServer) send(target, address string, internal bool) (int, string) {
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.RemoteAddr = address + ":40000"
	handler := s.handler
	if internal {
		handler = MarkInternalListener(handler)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder.Code, recorder.Body.String()
}

func peerAt(i int) string { return fmt.Sprintf("10.%d.%d.%d", i/65536%256, i/256%256, i%256) }

func TestRealIDsSeenFirstAfterAStartAllAnswer(t *testing.T) {
	// Nothing is held; each lookup moves the clock by step, so 1,000 lookups take one or five fake seconds.
	for _, step := range []time.Duration{time.Millisecond, 5 * time.Millisecond} {
		server := newLimitedServer(1000, 0)
		server.aliases.step = step
		for i := 0; i < 1000; i++ {
			code, seen := server.send("/api/projects/"+realID(i)+"/schema", peerAt(i), false)
			if code != http.StatusOK || seen != "/api/projects/"+realKey(i)+"/schema" {
				t.Fatalf("step %v, real id %d: %d %q", step, i, code, seen)
			}
		}
	}
}

func TestRealDatabasesAnswerRightAfterAStartWhileUnknownIDsAreRefused(t *testing.T) {
	server := newLimitedServer(1000, 0)
	if err := server.resolver.Warm(context.Background(), server.aliases.list); err != nil {
		t.Fatal(err)
	}
	refusedUnknown, refusedReal := 0, 0
	for i := 0; i < 1000; i++ {
		if code, _ := server.send(fmt.Sprintf("/api/projects/db-unknown%d/schema", i), peerAt(i), false); code == http.StatusTooManyRequests {
			refusedUnknown++
		}
		code, seen := server.send("/projects/"+realID(i)+"/info", peerAt(100000+i), false)
		if code != http.StatusOK || seen != "/projects/"+realKey(i)+"/info" {
			refusedReal++
		}
	}
	if refusedUnknown == 0 {
		t.Fatal("no unknown id was refused: the check below proves nothing")
	}
	if refusedReal != 0 {
		t.Errorf("%d of 1,000 real databases did not answer", refusedReal)
	}
	if again := server.aliases.lookups() - (1000 - refusedUnknown); again != 0 {
		t.Errorf("%d real ids were looked up after the warm start", again)
	}
}

func TestUnknownDatabaseIDsCostABoundedNumberOfLookups(t *testing.T) {
	for _, addresses := range []int{1, 1000} {
		server := newLimitedServer(0, 0)
		const ids = 50000
		const step = 200 * time.Microsecond // 50,000 requests over 10 fake seconds
		for i := 0; i < ids; i++ {
			server.send(fmt.Sprintf("/functions/v1/db-u%d/hello", i), peerAt(i%addresses), false)
			server.clock.Add(step)
		}
		bound := 100 + 50*(ids*step).Seconds() + 1
		if lookups := server.aliases.lookups(); lookups == 0 || float64(lookups) > bound {
			t.Errorf("%d addresses: %d lookups for %d unknown ids, want 1 to %.0f", addresses, lookups, ids, bound)
		}
	}
}

func TestEveryDatabasePathTakesTheLookupLimit(t *testing.T) {
	for _, prefix := range databasePathPrefixes {
		server := newLimitedServer(0, 0)
		refused := 0
		for i := 0; i < 300; i++ {
			if code, _ := server.send(fmt.Sprintf("%sdb-p%d/x", prefix, i), peerAt(i), false); code == http.StatusTooManyRequests {
				refused++
			}
		}
		if lookups := server.aliases.lookups(); lookups == 0 || lookups > 100 || refused == 0 {
			t.Errorf("%s: %d lookups and %d refused for 300 unknown ids at one moment", prefix, lookups, refused)
		}
	}
}

// spendShared sends unknown ids from many addresses at one moment and counts the refusals.
func (s *limitedServer) spendShared(t *testing.T, tag string) {
	t.Helper()
	refused := 0
	for i := 0; i < 1000; i++ {
		if code, _ := s.send(fmt.Sprintf("/api/projects/db-%s%d/schema", tag, i), peerAt(i), false); code == http.StatusTooManyRequests {
			refused++
		}
	}
	if refused == 0 {
		t.Fatal("no unknown id was refused")
	}
}

func TestARealDatabaseAnswersWhileUnknownIDsAreRefused(t *testing.T) {
	server := newLimitedServer(1, 0)
	target := "/api/projects/" + realID(0) + "/schema"
	if code, _ := server.send(target, "192.0.2.1", false); code != http.StatusOK {
		t.Fatalf("first ask: %d", code)
	}
	server.spendShared(t, "x")
	for _, from := range []string{"192.0.2.1", "192.0.2.99", peerAt(5)} {
		if code, seen := server.send(target, from, false); code != http.StatusOK || seen != "/api/projects/"+realKey(0)+"/schema" {
			t.Errorf("from %s: %d %q", from, code, seen)
		}
	}
}

func TestAKnownIDWhoseEntryRanOutIsRefreshedWithoutTheLimit(t *testing.T) {
	server := newLimitedServer(1, time.Minute)
	target := "/storage/v1/" + realID(0) + "/buckets/a/objects"
	if code, _ := server.send(target, "192.0.2.1", false); code != http.StatusOK {
		t.Fatalf("first ask: %d", code)
	}
	server.clock.Add(2 * time.Minute)
	server.spendShared(t, "y")
	if code, seen := server.send(target, "192.0.2.1", false); code != http.StatusOK || !strings.Contains(seen, realKey(0)) {
		t.Errorf("after its entry ran out: %d %q", code, seen)
	}
	server.aliases.mu.Lock()
	calls := server.aliases.calls[realID(0)]
	server.aliases.mu.Unlock()
	if calls != 2 {
		t.Errorf("looked up %d times, want 2 (the entry was refreshed)", calls)
	}
}

func TestANewDatabaseAnswersWhileOneAddressIsRefused(t *testing.T) {
	server := newLimitedServer(0, 0)
	refused := 0
	for i := 0; i < 200; i++ {
		if code, _ := server.send(fmt.Sprintf("/api/projects/db-z%d/schema", i), "203.0.113.7", false); code == http.StatusTooManyRequests {
			refused++
		}
	}
	if refused == 0 {
		t.Fatal("the busy address was never refused")
	}
	server.aliases.add("db-new0001", "proj-new0001")
	if code, seen := server.send("/api/projects/db-new0001/schema", "198.51.100.4", false); code != http.StatusOK || seen != "/api/projects/proj-new0001/schema" {
		t.Errorf("a database created a moment ago: %d %q", code, seen)
	}
}

func TestARefusalIsCountedWithoutTheID(t *testing.T) {
	server := newLimitedServer(0, 0)
	before := metrics.LookupRefusals("public")
	var last *httptest.ResponseRecorder
	for i := 0; i < 21; i++ {
		last = httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/projects/db-c%d/schema", i), nil)
		r.RemoteAddr = "203.0.113.9:40000"
		server.handler.ServeHTTP(last, r)
	}
	if last.Code != http.StatusTooManyRequests || last.Header().Get("Retry-After") == "" ||
		!strings.Contains(last.Body.String(), "too many requests, retry shortly") || strings.Contains(last.Body.String(), "db-c20") {
		t.Errorf("refusal: %d, Retry-After %q, body %q", last.Code, last.Header().Get("Retry-After"), last.Body.String())
	}
	if got := metrics.LookupRefusals("public") - before; got != 1 {
		t.Errorf("public refusals counted %v, want 1", got)
	}

	beforeInternal := metrics.LookupRefusals("internal")
	refused := 0
	for i := 0; i < 250; i++ {
		if code, _ := server.send(fmt.Sprintf("/internal/runtime/projects/db-i%d/status", i), "10.9.0.1", true); code == http.StatusTooManyRequests {
			refused++
		}
	}
	if got := metrics.LookupRefusals("internal") - beforeInternal; refused == 0 || got != float64(refused) {
		t.Errorf("internal: %d refused, %v counted", refused, got)
	}

	checkRefusalLabels(t)
}

// checkRefusalLabels fails when the refusal counter is missing or carries an id or an address.
func checkRefusalLabels(t *testing.T) {
	t.Helper()
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatal(err)
	}
	seen := false
	for _, family := range families {
		if family.GetName() != "excalibase_lookup_refusals_total" {
			continue
		}
		seen = true
		for _, metric := range family.GetMetric() {
			for _, label := range metric.GetLabel() {
				if label.GetName() != "listener" || strings.Contains(label.GetValue(), "db-") || strings.Contains(label.GetValue(), "203.0.113") {
					t.Errorf("the counter carries %s=%q", label.GetName(), label.GetValue())
				}
			}
		}
	}
	if !seen {
		t.Error("the refusal counter is not registered")
	}
}

func TestEachInternalCallerHasItsOwnAllowanceThroughTheRouter(t *testing.T) {
	server := newLimitedServer(3, 0)
	refusedBusy := 0
	for second := 0; second < 3; second++ {
		for i := 0; i < 250; i++ {
			if code, _ := server.send(fmt.Sprintf("/internal/runtime/projects/db-i%d-%d/status", second, i), "10.1.0.1", true); code == http.StatusTooManyRequests {
				refusedBusy++
			}
			if i == 249 {
				// at the same moment as the busy caller's last lookup of this second
				target := "/internal/runtime/projects/" + realID(second) + "/status"
				if code, seen := server.send(target, "10.1.0.2", true); code != http.StatusOK || seen != "/internal/runtime/projects/"+realKey(second)+"/status" {
					t.Errorf("second %d: the other internal caller got %d %q", second, code, seen)
				}
			}
			server.clock.Add(4 * time.Millisecond)
		}
	}
	if refusedBusy == 0 {
		t.Error("the busy internal caller was never refused")
	}
}

// slowAliases finds every db- id after a real pause, as a lookup on a busy pool would.
type slowAliases struct {
	pause time.Duration
	mu    sync.Mutex
	total int
}

func (a *slowAliases) DatabaseKey(_ context.Context, alias string) (string, bool, error) {
	time.Sleep(a.pause)
	a.mu.Lock()
	a.total++
	a.mu.Unlock()
	return "proj-" + strings.TrimPrefix(alias, "db-"), true, nil
}

func (a *slowAliases) lookups() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.total
}

// slowServer is the db- rewrite over a real resolver and slowAliases, on the given clock.
func slowServer(aliases *slowAliases, now func() time.Time, hit time.Duration) (http.Handler, *dbid.Resolver) {
	resolver := dbid.NewResolver(aliases, dbid.Options{Hit: hit, Now: now})
	router := chi.NewRouter()
	router.Use(ResolveDatabaseID(resolver, lookuplimit.New(now)))
	router.HandleFunc("/*", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.URL.Path)
	})
	return router, resolver
}

func askFrom(handler http.Handler, target, address string) (int, string) {
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.RemoteAddr = address + ":40000"
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder.Code, recorder.Body.String()
}

func TestRealIDsAllAnswerThroughTheRouterWithTheRealClock(t *testing.T) {
	aliases := &slowAliases{pause: 5 * time.Millisecond}
	handler, _ := slowServer(aliases, time.Now, 0)
	var served, refused, wrong atomic.Int64
	var wg sync.WaitGroup
	start := time.Now()
	end := start.Add(time.Second)
	for g := 0; g < 32; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; time.Now().Before(end); i++ {
				id := fmt.Sprintf("g%d-n%d", g, i)
				code, seen := askFrom(handler, "/api/projects/db-"+id+"/schema", fmt.Sprintf("192.0.2.%d", g))
				switch {
				case code == http.StatusTooManyRequests:
					refused.Add(1)
				case code != http.StatusOK || seen != "/api/projects/proj-"+id+"/schema":
					wrong.Add(1)
				default:
					served.Add(1)
				}
			}
		}(g)
	}
	wg.Wait()
	elapsed := time.Since(start)
	if refused.Load() != 0 || wrong.Load() != 0 {
		t.Errorf("served %d, refused %d, wrong %d; want every real id served", served.Load(), refused.Load(), wrong.Load())
	}
	// More were served than the shared allowance holds and earns: what they spent came back.
	if bound := 100 + 50*elapsed.Seconds() + 1; float64(served.Load()) <= bound {
		t.Errorf("served %d in %v, not more than %.0f: the check above proves nothing", served.Load(), elapsed, bound)
	}
}

func TestManyCallersRefreshingAKnownIDAllAnswer(t *testing.T) {
	clock := newLookupClock()
	aliases := &slowAliases{pause: 5 * time.Millisecond}
	handler, _ := slowServer(aliases, clock.Now, time.Minute)
	target := "/projects/db-known/info"
	if code, _ := askFrom(handler, target, "192.0.2.1"); code != http.StatusOK {
		t.Fatalf("first ask: %d", code)
	}
	clock.Add(2 * time.Minute)
	var failed atomic.Int64
	var wg sync.WaitGroup
	for g := 0; g < 1000; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			if code, seen := askFrom(handler, target, peerAt(g)); code != http.StatusOK || seen != "/projects/proj-known/info" {
				failed.Add(1)
			}
		}(g)
	}
	wg.Wait()
	if failed.Load() != 0 {
		t.Errorf("%d of 1,000 callers of a known id did not get it", failed.Load())
	}
	t.Logf("lookups for one known id refreshed by 1,000 callers at once: %d", aliases.lookups()-1)
}

// failingAliases answers every lookup with an error, as a struggling platform database would.
type failingAliases struct {
	mu    sync.Mutex
	total int
}

func (a *failingAliases) DatabaseKey(context.Context, string) (string, bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.total++
	return "", false, errors.New("platform database unavailable")
}

func TestAFailedLookupKeepsItsAllowance(t *testing.T) {
	clock := newLookupClock()
	aliases := &failingAliases{}
	resolver := dbid.NewResolver(aliases, dbid.Options{Now: clock.Now})
	router := chi.NewRouter()
	router.Use(ResolveDatabaseID(resolver, lookuplimit.New(clock.Now)))
	router.HandleFunc("/*", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.URL.Path)
	})
	for i := 0; i < 100; i++ {
		if code, _ := askFrom(router, fmt.Sprintf("/api/projects/db-f%d/schema", i), peerAt(i)); code != http.StatusServiceUnavailable {
			t.Fatalf("lookup %d: %d, want 503", i, code)
		}
	}
	code, _ := askFrom(router, "/api/projects/db-f100/schema", "198.51.100.200")
	aliases.mu.Lock()
	lookups := aliases.total
	aliases.mu.Unlock()
	if code != http.StatusTooManyRequests || lookups != 100 {
		t.Errorf("after 100 failed lookups a new address got %d with %d lookups; want 429 and 100", code, lookups)
	}
}

func TestANewDatabaseIsServedSoonAfterTheFloodEnds(t *testing.T) {
	server := newLimitedServer(0, 0)
	server.aliases.add("db-new0001", "proj-new0001")
	target := "/api/projects/db-new0001/schema"
	refused := 0
	for tick := 0; tick < 20; tick++ { // two fake seconds of unknown ids from many addresses
		for i := 0; i < 1000; i++ {
			server.send(fmt.Sprintf("/api/projects/db-flood%d-%d/schema", tick, i), peerAt(i), false)
		}
		if code, _ := server.send(target, "198.51.100.4", false); code == http.StatusTooManyRequests {
			refused++
		}
		server.clock.Add(100 * time.Millisecond)
	}
	if refused == 0 {
		t.Fatal("the new database was never refused during the flood: the check below proves nothing")
	}
	const soon = time.Second
	for waited := time.Duration(0); waited <= soon; waited += 10 * time.Millisecond {
		if code, seen := server.send(target, "198.51.100.4", false); code == http.StatusOK && seen == "/api/projects/proj-new0001/schema" {
			return
		}
		server.clock.Add(10 * time.Millisecond)
	}
	t.Errorf("the new database was still refused %v after the flood ended", soon)
}
