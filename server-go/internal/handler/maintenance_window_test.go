package handler

import (
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

const storedWindow = `{"window":"saturday 03:00","durationMinutes":120,"autoMinorVersionUpgrade":true}`

func routerWithStoredWindow(t *testing.T) (chi.Router, *storage.FileSystemStore) {
	t.Helper()
	r, store, mock := fullRouterWithOpsRoutes(t)
	seedInstance(store, mock)
	if w := doRequest(r, "PUT", testMaintWindowPath, storedWindow); w.Code != http.StatusOK {
		t.Fatalf("store window: %d %s", w.Code, w.Body.String())
	}
	return r, store
}

func windowOf(t *testing.T, store *storage.FileSystemStore) *domain.DatabaseInstance {
	t.Helper()
	inst, err := store.FindByProjectID("test-db")
	if err != nil || inst == nil {
		t.Fatalf("find: %v %v", inst, err)
	}
	return inst
}

func assertWindow(t *testing.T, store *storage.FileSystemStore, window string, minutes int, auto bool) {
	t.Helper()
	inst := windowOf(t, store)
	if inst.MaintenanceWindow != window || inst.MaintenanceWindowDurationMinutes == nil ||
		*inst.MaintenanceWindowDurationMinutes != minutes {
		t.Errorf("window = %q %v, want %q %d", inst.MaintenanceWindow, inst.MaintenanceWindowDurationMinutes, window, minutes)
	}
	if inst.AutoMinorVersionUpgrade == nil || *inst.AutoMinorVersionUpgrade != auto {
		t.Errorf("autoMinorVersionUpgrade = %v, want %v", inst.AutoMinorVersionUpgrade, auto)
	}
}

func TestSetMaintenanceWindow_RefusesAnEmptyBodyAndUnknownFields(t *testing.T) {
	for _, body := range []string{
		`{}`,
		`null`,
		`{"window":null}`,
		`{"windw":"sunday 02:00","durationMinutes":120}`,
		`{"window":"sunday 02:00","durationMinutes":120,"extra":1}`,
		`{"durationMinutes":0}`,
		`{"durationMinutes":120}`,
		`{"lastSkip":null,"nextRunAt":"2026-12-27T02:00:00Z"}`,
	} {
		r, store := routerWithStoredWindow(t)
		w := doRequest(r, "PUT", testMaintWindowPath, body)
		if w.Code != http.StatusBadRequest {
			t.Errorf("body %s: got %d %s, want 400", body, w.Code, w.Body.String())
		}
		for _, field := range []string{"window", "durationMinutes"} {
			if !strings.Contains(w.Body.String(), field) {
				t.Errorf("body %s: the refusal %s does not name %s", body, w.Body.String(), field)
			}
		}
		assertWindow(t, store, "saturday 03:00", 120, true)
	}
}

func TestSetMaintenanceWindow_ExplicitResetStillWorks(t *testing.T) {
	r, store := routerWithStoredWindow(t)
	if w := doRequest(r, "PUT", testMaintWindowPath, `{"window":"","durationMinutes":0}`); w.Code != http.StatusOK {
		t.Fatalf("reset: %d %s", w.Code, w.Body.String())
	}
	assertWindow(t, store, "", 0, true)
}

func TestSetMaintenanceWindow_AutoUpgradeOnlyKeepsTheWindow(t *testing.T) {
	r, store := routerWithStoredWindow(t)
	if w := doRequest(r, "PUT", testMaintWindowPath, `{"autoMinorVersionUpgrade":false}`); w.Code != http.StatusOK {
		t.Fatalf("opt out: %d %s", w.Code, w.Body.String())
	}
	assertWindow(t, store, "saturday 03:00", 120, false)
}

// A caller may send back what GET answered: its read-only fields are known, not typos.
func TestSetMaintenanceWindow_AcceptsTheGetAnswerSentBack(t *testing.T) {
	r, store := routerWithStoredWindow(t)
	got := doRequest(r, "GET", testMaintWindowPath, "")
	if w := doRequest(r, "PUT", testMaintWindowPath, got.Body.String()); w.Code != http.StatusOK {
		t.Fatalf("round trip of %s: %d %s", got.Body.String(), w.Code, w.Body.String())
	}
	assertWindow(t, store, "saturday 03:00", 120, true)
}
