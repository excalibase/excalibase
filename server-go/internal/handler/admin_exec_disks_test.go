package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/go-chi/chi/v5"
)

func scanOf(apps ...ExecDiskApp) func() ExecDiskScan {
	return func() ExecDiskScan { return ExecDiskScan{Apps: apps, ScannedAt: time.Now()} }
}

const execDisksPath = "/api/admin/attention/exec-disks"

func execDisksRouter(role, scopes string, source func() ExecDiskScan) http.Handler {
	h := NewAdminAttentionHandler(adminconsole.NewAttention(&fakeAttentionReader{}))
	if source != nil {
		h = h.WithExecDisks(source)
	}
	r := chi.NewRouter()
	r.Use(attentionUser(role, scopes))
	r.Route("/api/admin/attention", func(r chi.Router) { h.Routes(r) })
	return r
}

func TestAdminExecDisks_CountAndListForAPlatformAdminSession(t *testing.T) {
	source := scanOf(ExecDiskApp{ProjectID: "p1", AppID: "a1", Reason: "created before noexec"}, ExecDiskApp{ProjectID: "p2", AppID: "a2", Reason: "created before noexec"})
	w := attentionGet(execDisksRouter("platform_admin", auth.ScopeSession, source), execDisksPath)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var report struct {
		Count int
		Apps  []struct{ ProjectID, AppID, Reason string }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Count != 2 || len(report.Apps) != 2 || report.Apps[1].AppID != "a2" || report.Apps[1].Reason != "created before noexec" {
		t.Errorf("report %+v", report)
	}
	empty := attentionGet(execDisksRouter("platform_admin", auth.ScopeSession, scanOf()), execDisksPath)
	if !strings.Contains(empty.Body.String(), `"apps":[]`) || !strings.Contains(empty.Body.String(), `"count":0`) {
		t.Errorf("an empty list must read count 0 and an empty array: %s", empty.Body.String())
	}
}

func TestAdminExecDisks_SameGateAsTheConsoleAndUnmountedWithoutASource(t *testing.T) {
	source := scanOf()
	for _, role := range []string{"platform_operator", "platform_viewer", "user"} {
		if w := attentionGet(execDisksRouter(role, auth.ScopeSession, source), execDisksPath); w.Code != http.StatusForbidden {
			t.Errorf("%s = %d, want 403", role, w.Code)
		}
	}
	if w := attentionGet(execDisksRouter("platform_admin", auth.ScopeRead, source), execDisksPath); w.Code != http.StatusForbidden {
		t.Errorf("an access token = %d, want 403", w.Code)
	}
	if w := attentionGet(execDisksRouter("platform_admin", auth.ScopeSession, nil), execDisksPath); w.Code != http.StatusNotFound {
		t.Errorf("no source = %d, want the unmounted route's 404", w.Code)
	}
	post := httptest.NewRecorder()
	execDisksRouter("platform_admin", auth.ScopeSession, source).ServeHTTP(post, httptest.NewRequest(http.MethodPost, execDisksPath, nil))
	if post.Code == http.StatusOK {
		t.Error("a write was answered")
	}
}

func TestAdminExecDisks_NoSuccessfulScanIsNotACountOfZero(t *testing.T) {
	never := func() ExecDiskScan { return ExecDiskScan{} }
	if w := attentionGet(execDisksRouter("platform_admin", auth.ScopeSession, never), execDisksPath); w.Code != http.StatusServiceUnavailable {
		t.Errorf("no scan yet = %d, want 503, not a count nothing checked", w.Code)
	}
	stale := func() ExecDiskScan { return ExecDiskScan{ScannedAt: time.Now(), Stale: true} }
	w := attentionGet(execDisksRouter("platform_admin", auth.ScopeSession, stale), execDisksPath)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"stale":true`) {
		t.Errorf("a failed latest scan must say so: %d %s", w.Code, w.Body.String())
	}
}
