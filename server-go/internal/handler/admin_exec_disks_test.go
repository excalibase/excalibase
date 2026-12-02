package handler

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/go-chi/chi/v5"
	"net/http/httptest"
	"strings"
)

const execDisksPath = "/api/admin/attention/exec-disks"

func execDisksRouter(role, scopes string, source func() []ExecDiskApp) http.Handler {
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
	source := func() []ExecDiskApp {
		return []ExecDiskApp{{ProjectID: "p1", AppID: "a1"}, {ProjectID: "p2", AppID: "a2"}}
	}
	w := attentionGet(execDisksRouter("platform_admin", auth.ScopeSession, source), execDisksPath)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var report struct {
		Count int
		Apps  []struct{ ProjectID, AppID string }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Count != 2 || len(report.Apps) != 2 || report.Apps[1].AppID != "a2" {
		t.Errorf("report %+v", report)
	}
	empty := attentionGet(execDisksRouter("platform_admin", auth.ScopeSession, func() []ExecDiskApp { return nil }), execDisksPath)
	if !strings.Contains(empty.Body.String(), `"apps":[]`) || !strings.Contains(empty.Body.String(), `"count":0`) {
		t.Errorf("an empty list must read count 0 and an empty array: %s", empty.Body.String())
	}
}

func TestAdminExecDisks_SameGateAsTheConsoleAndUnmountedWithoutASource(t *testing.T) {
	source := func() []ExecDiskApp { return nil }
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
