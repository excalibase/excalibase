package mcpserver

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// The proxy in front of /mcp cuts a call that has sent no byte for about 100 s.
func TestApplyMigrationWatchEndsWellBeforeTheProxyCutsTheCall(t *testing.T) {
	if migrationWatchLimit != 80*time.Second {
		t.Fatalf("watch limit %s", migrationWatchLimit)
	}
}

// watched answers one migration path after a delay, or never when the delay is negative (until the caller gives up).
type watched struct {
	*fakeRoutes
	slowMethod string
	delay      time.Duration
}

func (w watched) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	if r.Method == w.slowMethod && strings.HasPrefix(r.URL.Path, provisionA+"/migrations") {
		if w.delay < 0 {
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		} else {
			time.Sleep(w.delay)
		}
	}
	w.fakeRoutes.ServeHTTP(rw, r)
}

func timedApply(t *testing.T, routes watched) (map[string]any, time.Duration) {
	t.Helper()
	routes.on(http.MethodPost, provisionA+"/migrations/", 202, runningBody)
	routes.on(http.MethodGet, provisionA+"/migrations/mig-9", 200, runningBody)
	cs := session(t, routes, &recordingAudit{}, writeCaller())
	started := time.Now()
	res := callTool(t, cs, "apply_migration", applyArgs())
	took := time.Since(started)
	if res.IsError {
		t.Fatalf("a run that is still going is not an error: %+v", res)
	}
	out := structured(t, res)
	if note, _ := out["note"].(string); !strings.Contains(note, "mig-9") || !strings.Contains(note, "do not run it again") {
		t.Fatalf("out = %v", out)
	}
	return out, took
}

// The limit is for the whole call: the time the POST already took counts.
func TestApplyMigrationWatchCountsTheTimeThePostTook(t *testing.T) {
	fastPolling(t, time.Second)
	_, took := timedApply(t, watched{fakeRoutes: newFakeRoutes(), slowMethod: http.MethodPost, delay: 900 * time.Millisecond})
	if took > 1500*time.Millisecond {
		t.Fatalf("the call took %s with a 1s limit", took)
	}
}

// A status read that hangs is cut at the limit too.
func TestApplyMigrationWatchCutsAHangingStatusRead(t *testing.T) {
	fastPolling(t, 200*time.Millisecond)
	_, took := timedApply(t, watched{fakeRoutes: newFakeRoutes(), slowMethod: http.MethodGet, delay: -1})
	if took > 2*time.Second {
		t.Fatalf("the call took %s with a 200ms limit", took)
	}
}
