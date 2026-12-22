package mcpserver

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

const (
	runningBody = `{"id":"mig-9","status":"RUNNING","sql":"select pg_sleep(40)"}`
	appliedBody = `{"id":"mig-9","status":"APPLIED","sql":"select pg_sleep(40)","output":"ok","executionTimeMs":40000}`
)

// sequenced answers a path with one reply per call (the last one for every call after) and leaves every other path
// to the fake routes, which also keep the record of the calls.
type sequenced struct {
	*fakeRoutes
	seq map[string][]cannedReply
}

func newSequenced(routes *fakeRoutes) *sequenced {
	return &sequenced{fakeRoutes: routes, seq: map[string][]cannedReply{}}
}

func (s *sequenced) onSequence(method, path string, replies ...cannedReply) {
	s.seq[method+" "+path] = replies
}

func (s *sequenced) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key := r.Method + " " + r.URL.Path
	s.mu.Lock()
	queue := s.seq[key]
	if len(queue) > 1 {
		s.seq[key] = queue[1:]
	}
	if len(queue) > 0 {
		s.calls = append(s.calls, recordedCall{Method: r.Method, Path: r.URL.Path})
	}
	s.mu.Unlock()
	if len(queue) == 0 {
		s.fakeRoutes.ServeHTTP(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(queue[0].status)
	_, _ = w.Write([]byte(queue[0].body))
}

func fastPolling(t *testing.T, wait time.Duration) {
	t.Helper()
	every, limit := migrationPollEvery, migrationWatchLimit
	migrationPollEvery, migrationWatchLimit = 5*time.Millisecond, wait
	t.Cleanup(func() { migrationPollEvery, migrationWatchLimit = every, limit })
}

func applyArgs() map[string]any {
	return map[string]any{"project_id": testProjectA, "name": "slow", "sql": "select pg_sleep(40)"}
}

// A migration over 20 seconds answers 202 RUNNING. The tool waits for it and gives the final record.
func TestApplyMigrationPollsARunningMigrationToItsFinalRecord(t *testing.T) {
	fastPolling(t, time.Minute)
	fake := newFakeRoutes()
	fake.on(http.MethodPost, provisionA+"/migrations/", 202, runningBody)
	routes := newSequenced(fake)
	routes.onSequence(http.MethodGet, provisionA+"/migrations/mig-9",
		cannedReply{202, runningBody}, cannedReply{200, runningBody}, cannedReply{200, appliedBody})
	cs := session(t, routes, &recordingAudit{}, writeCaller())

	out := structured(t, callTool(t, cs, "apply_migration", applyArgs()))
	migration, _ := out["migration"].(map[string]any)
	if migration["status"] != "APPLIED" || migration["id"] != "mig-9" {
		t.Fatalf("out = %v", out)
	}
	if _, has := out["note"]; has {
		t.Errorf("a finished migration carries a still-running note: %v", out)
	}
	reads := 0
	for _, c := range routes.calls {
		if c.Method == http.MethodGet && c.Path == provisionA+"/migrations/mig-9" {
			reads++
		}
	}
	if reads != 3 {
		t.Errorf("%d status reads, want 3", reads)
	}
}

// Past its watch the tool does not hide the run: it answers RUNNING with the id and says to look again.
func TestApplyMigrationAnswersRunningWithItsIDWhenTheWatchEnds(t *testing.T) {
	fastPolling(t, 40*time.Millisecond)
	routes := newFakeRoutes()
	routes.on(http.MethodPost, provisionA+"/migrations/", 202, runningBody)
	routes.on(http.MethodGet, provisionA+"/migrations/mig-9", 200, runningBody)
	cs := session(t, routes, &recordingAudit{}, writeCaller())

	res := callTool(t, cs, "apply_migration", applyArgs())
	if res.IsError {
		t.Fatalf("a run that is still going is not an error: %+v", res)
	}
	out := structured(t, res)
	migration, _ := out["migration"].(map[string]any)
	note, _ := out["note"].(string)
	if migration["status"] != "RUNNING" || migration["id"] != "mig-9" || !strings.Contains(note, "mig-9") || !strings.Contains(note, "do not run it again") {
		t.Fatalf("out = %v", out)
	}
}

func TestApplyMigrationAFinalRecordIsNotPolled(t *testing.T) {
	fastPolling(t, time.Minute)
	routes := newFakeRoutes()
	routes.on(http.MethodPost, provisionA+"/migrations/", 200, appliedBody)
	cs := session(t, routes, &recordingAudit{}, writeCaller())
	out := structured(t, callTool(t, cs, "apply_migration", applyArgs()))
	if migration, _ := out["migration"].(map[string]any); migration["status"] != "APPLIED" {
		t.Fatalf("out = %v", out)
	}
	for _, c := range routes.calls {
		if c.Method == http.MethodGet && strings.Contains(c.Path, "/migrations/mig-9") {
			t.Error("a migration that had already ended was read again")
		}
	}
}

// A status read that keeps failing ends the watch with the id, not with a lost migration.
func TestApplyMigrationAFailingStatusReadStillNamesTheRun(t *testing.T) {
	fastPolling(t, time.Minute)
	routes := newFakeRoutes()
	routes.on(http.MethodPost, provisionA+"/migrations/", 202, runningBody)
	routes.on(http.MethodGet, provisionA+"/migrations/mig-9", 500, `{"error":"x"}`)
	cs := session(t, routes, &recordingAudit{}, writeCaller())
	res := callTool(t, cs, "apply_migration", applyArgs())
	out := structured(t, res)
	if note, _ := out["note"].(string); res.IsError || !strings.Contains(note, "mig-9") {
		t.Fatalf("res.IsError=%v out = %v", res.IsError, out)
	}
}
