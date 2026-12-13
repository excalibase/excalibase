package shadow

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
	"github.com/go-chi/chi/v5"
)

// answering mounts one route that answers with the status the request asks for in ?s=,
// as the user (nil is nobody signed in), behind the shadow check.
func answering(shadow *Shadow, user *domain.User, method, pattern string) http.Handler {
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if user != nil {
				r = r.WithContext(auth.SetToken(auth.SetUser(r.Context(), user), &domain.AccessToken{Scopes: auth.ScopeSession}))
			}
			next.ServeHTTP(w, r)
		})
	})
	router.Use(shadow.Middleware)
	router.Method(method, pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status, _ := strconv.Atoi(r.URL.Query().Get("s"))
		w.WriteHeader(status)
	}))
	return router
}

func send(handler http.Handler, method, path string, status int) {
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(method, path+"?s="+strconv.Itoa(status), nil))
}

func TestARealMismatchIsLoggedAfterManyMatches(t *testing.T) {
	out := captureLog(t)
	got := &recorded{}
	shadow := shadowOver(true, &directory{}, got, nil)
	defer shadow.Close()
	handler := answering(shadow, aMember(), http.MethodGet, aPattern)
	for i := 0; i < 50; i++ {
		send(handler, http.MethodGet, aRoute, http.StatusNotFound)
	}
	shadow.Idle()
	if matches := got.ofKind(KindCompared); matches != 50 || out.Len() != 0 {
		t.Fatalf("the 50 requests were not 50 quiet matches: %d compared, log %q", matches, out.String())
	}
	send(handler, http.MethodGet, aRoute, http.StatusOK)
	shadow.Idle()
	if !strings.Contains(out.String(), "iam shadow mismatch") {
		t.Fatalf("50 matches used the log budget and the mismatch went unlogged: %q", out.String())
	}
}

// pathOf fills a route pattern with values.
func pathOf(pattern string) string {
	path := pattern
	for strings.Contains(path, "{") {
		open := strings.Index(path, "{")
		path = path[:open] + "x1" + path[open+strings.Index(path[open:], "}")+1:]
	}
	return strings.ReplaceAll(path, "*", "x1")
}

// rowsOf are the write rows of one action, as the route table has them.
func rowsOf(t *testing.T, action authz.Action) []routepolicy.Key {
	t.Helper()
	index, err := routepolicy.Index()
	if err != nil {
		t.Fatal(err)
	}
	var keys []routepolicy.Key
	for key, row := range index {
		if row.Action == action && key.Method != http.MethodGet && key.Method != http.MethodHead && key.Method != http.MethodOptions {
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		t.Fatalf("no write row for %s", action)
	}
	return keys
}

// rowOf is the write row of one action and method.
func rowOf(t *testing.T, action authz.Action, method string) routepolicy.Key {
	t.Helper()
	for _, key := range rowsOf(t, action) {
		if key.Method == method {
			return key
		}
	}
	t.Fatalf("no %s row for %s", method, action)
	return routepolicy.Key{}
}

// outcome sends one succeeded write as the user (nil is nobody) and counts what the shadow made of it.
// pathUser, when set, is the member the path names.
func outcome(t *testing.T, key routepolicy.Key, user *domain.User, dir *directory, status int, pathUser string) (skipped, compared int) {
	t.Helper()
	got := &recorded{}
	shadow := shadowOver(true, dir, got, nil)
	defer shadow.Close()
	path := strings.ReplaceAll(key.Pattern, "{userId}", "x1")
	if pathUser != "" {
		path = strings.ReplaceAll(key.Pattern, "{userId}", pathUser)
	}
	send(answering(shadow, user, key.Method, key.Pattern), key.Method, pathOf(path), status)
	shadow.Idle()
	return got.ofKind(KindSkippedStateChanged), got.ofKind(KindCompared)
}

func TestASignedInDeleteThatRemovedTheResourceIsSkipped(t *testing.T) {
	for _, action := range []authz.Action{authz.OrgDelete, authz.ProjectDelete, authz.DatabaseDelete} {
		t.Run(string(action), func(t *testing.T) {
			key := rowsOf(t, action)[0]
			skipped, compared := outcome(t, key, aMember(), &directory{noOrg: true}, http.StatusNoContent, "")
			if skipped != 1 || compared != 0 {
				t.Fatalf("skipped %d, compared %d", skipped, compared)
			}
		})
	}
}

func TestAnAnonymousSucceededWriteStaysAMismatch(t *testing.T) {
	for _, action := range []authz.Action{
		authz.OrgDelete, authz.ProjectDelete, authz.DatabaseDelete, authz.IAMRemoveMember, authz.IAMUpdateMember, authz.IAMManageProjectMembers,
	} {
		for _, key := range rowsOf(t, action) {
			t.Run(string(action)+" "+key.String(), func(t *testing.T) {
				skipped, compared := outcome(t, key, nil, &directory{noOrg: true}, http.StatusNoContent, "usr-1")
				if skipped != 0 || compared != 1 {
					t.Fatalf("skipped %d, compared %d", skipped, compared)
				}
			})
		}
	}
}

func TestAMemberAddedByANonAdminStaysAMismatch(t *testing.T) {
	key := rowOf(t, authz.IAMManageProjectMembers, http.MethodPost)
	skipped, compared := outcome(t, key, aMember(), &directory{}, http.StatusCreated, "usr-1")
	if skipped != 0 || compared != 1 {
		t.Fatalf("skipped %d, compared %d", skipped, compared)
	}
}

func TestChangingSomeoneElsesMembershipStaysAMismatch(t *testing.T) {
	for _, key := range []routepolicy.Key{
		rowOf(t, authz.IAMUpdateMember, http.MethodPatch), rowOf(t, authz.IAMRemoveMember, http.MethodDelete),
		rowOf(t, authz.IAMManageProjectMembers, http.MethodPatch), rowOf(t, authz.IAMManageProjectMembers, http.MethodDelete),
	} {
		t.Run(key.String(), func(t *testing.T) {
			skipped, compared := outcome(t, key, aMember(), &directory{}, http.StatusOK, "usr-2")
			if skipped != 0 || compared != 1 {
				t.Fatalf("skipped %d, compared %d", skipped, compared)
			}
		})
	}
}

func TestChangingYourOwnMembershipIsSkipped(t *testing.T) {
	for _, key := range []routepolicy.Key{
		rowOf(t, authz.IAMUpdateMember, http.MethodPatch), rowOf(t, authz.IAMRemoveMember, http.MethodDelete),
	} {
		t.Run(key.String(), func(t *testing.T) {
			skipped, compared := outcome(t, key, aMember(), &directory{}, http.StatusOK, "usr-1")
			if skipped != 1 || compared != 0 {
				t.Fatalf("skipped %d, compared %d", skipped, compared)
			}
		})
	}
}

func TestARevokeThatSucceededStaysAMismatch(t *testing.T) {
	for _, action := range []authz.Action{
		authz.ProjectRevokeAiToken, authz.DatabaseRevokeSDKKey, authz.StorageRevokeAccessKey, authz.SelfRevokeKey,
	} {
		for _, key := range rowsOf(t, action) {
			t.Run(string(action)+" "+key.String(), func(t *testing.T) {
				skipped, compared := outcome(t, key, aMember(), &directory{}, http.StatusOK, "usr-1")
				if skipped != 0 || compared != 1 {
					t.Fatalf("skipped %d, compared %d", skipped, compared)
				}
			})
		}
	}
}

func TestOtherWritesAndFailedStateChangesStillCountAsMismatches(t *testing.T) {
	cases := []struct {
		name   string
		action authz.Action
		status int
	}{
		{"an ordinary write that succeeded", authz.DatabaseSetPermission, http.StatusOK},
		{"an ordinary write that created", authz.SchemaWriteRows, http.StatusCreated},
		{"a delete that failed", authz.ProjectDelete, http.StatusBadRequest},
		{"a member removal that failed", authz.IAMRemoveMember, http.StatusConflict},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			skipped, compared := outcome(t, rowsOf(t, tc.action)[0], aMember(), &directory{noOrg: true}, tc.status, "usr-1")
			if skipped != 0 || compared != 1 {
				t.Fatalf("skipped %d, compared %d", skipped, compared)
			}
		})
	}
}

func TestABusyPoolGetsNoQuery(t *testing.T) {
	dir, got := &directory{}, &recorded{}
	busy := sql.DBStats{MaxOpenConnections: 10, InUse: 5}
	shadow := shadowOver(true, dir, got, func(o *Options) { o.PoolStats = func() sql.DBStats { return busy } })
	defer shadow.Close()
	send(answering(shadow, aMember(), http.MethodGet, aPattern), http.MethodGet, aRoute, http.StatusOK)
	shadow.Idle()
	if dir.callCount() != 0 || got.ofKind(KindSkippedPoolBusy) != 1 {
		t.Fatalf("queries %d, results %+v", dir.callCount(), got.all())
	}
}

func TestAPoolBelowHalfIsChecked(t *testing.T) {
	dir, got := &directory{}, &recorded{}
	quiet := sql.DBStats{MaxOpenConnections: 10, InUse: 4}
	shadow := shadowOver(true, dir, got, func(o *Options) { o.PoolStats = func() sql.DBStats { return quiet } })
	defer shadow.Close()
	send(answering(shadow, aMember(), http.MethodGet, aPattern), http.MethodGet, aRoute, http.StatusOK)
	shadow.Idle()
	if dir.callCount() == 0 || got.ofKind(KindSkippedPoolBusy) != 0 {
		t.Fatalf("queries %d, results %+v", dir.callCount(), got.all())
	}
}

func TestTheCheckUsesTwoWorkers(t *testing.T) {
	if workers := New(Options{}).workers; workers != 2 {
		t.Fatalf("%d workers, want 2", workers)
	}
}

func TestAClosedShadowChecksAndCountsNothing(t *testing.T) {
	got := &recorded{}
	shadow := shadowOver(true, &directory{}, got, func(o *Options) { o.QueueSize = 1 })
	handler := answering(shadow, aMember(), http.MethodGet, aPattern)
	shadow.Close()
	for i := 0; i < 5; i++ {
		send(handler, http.MethodGet, aRoute, http.StatusOK)
	}
	if results := got.all(); len(results) != 0 {
		t.Fatalf("a closed shadow reported %+v", results)
	}
}

// These routes authenticate below the shadow (the function JWT, the runtime token, the forwarder and
// registry credentials), so the shadow sees nobody signed in and must not judge them.
func TestRoutesThatAuthenticateBelowAreSkippedByFamily(t *testing.T) {
	want := map[routepolicy.AuthClass]Kind{
		routepolicy.AuthFunctionJWT: KindSkippedFunctionJWT, routepolicy.AuthRuntimeToken: KindSkippedRuntimeToken,
		routepolicy.AuthForwarderToken: KindSkippedInternalToken, routepolicy.AuthRegistryPull: KindSkippedInternalToken,
		routepolicy.AuthWakerToken: KindSkippedInternalToken,
	}
	index, err := routepolicy.Index()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[Kind]int{}
	for key, row := range index {
		kind, below := want[row.Auth]
		if !below || key.Method == http.MethodOptions {
			continue
		}
		got := &recorded{}
		shadow := shadowOver(true, &directory{}, got, nil)
		send(answering(shadow, nil, key.Method, key.Pattern), key.Method, pathOf(key.Pattern), http.StatusOK)
		shadow.Idle()
		shadow.Close()
		if got.ofKind(kind) != 1 || got.ofKind(KindCompared) != 0 {
			t.Errorf("%s: want %s, got %+v", key, kind, got.all())
		}
		seen[kind]++
	}
	for _, kind := range want {
		if seen[kind] == 0 {
			t.Errorf("no route of %s", kind)
		}
	}
}

func TestCloseRacingTheFirstRequestsLeavesNoWorker(t *testing.T) {
	for round := 0; round < 50; round++ {
		shadow := shadowOver(true, &directory{}, &recorded{}, nil)
		handler := answering(shadow, aMember(), http.MethodGet, aPattern)
		var requests sync.WaitGroup
		for i := 0; i < 4; i++ {
			requests.Add(1)
			go func() {
				defer requests.Done()
				send(handler, http.MethodGet, aRoute, http.StatusOK)
			}()
		}
		shadow.Close()
		started := shadow.started.Load()
		requests.Wait()
		if after := shadow.started.Load(); after != started {
			t.Fatalf("round %d: workers started: %v when Close returned, %v after", round, started, after)
		}
		shadow.Close()
	}
}
