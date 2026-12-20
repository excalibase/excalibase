package handler

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// seedCompletedBackup is a finished backup of seedInstance's project.
func seedCompletedBackup(mock *k8s.MockClient) {
	done := k8s.BuildManualBackup(domain.NewInfraNames("test-db"), "org1-test-db", "b1")
	_ = unstructured.SetNestedMap(done.Object, map[string]interface{}{"phase": "completed", "backupId": "barman-b1"}, "status")
	mock.CRDs["org1-test-db/b1"] = done
}

// Without one, a restore with nothing chosen is refused and says why.
func TestRestoreWithNothingChosenAndNoCompletedBackupIsRefused(t *testing.T) {
	r, store, mock := fullRouter(t)
	seedInstance(store, mock)
	for _, body := range []string{`{"newProjectName":"copy"}`, `{"mode":"in_place","confirmReplace":true}`} {
		w := doRequest(r, "POST", "/api/provision/test-db/backup/restore", body)
		if w.Code != 409 || !strings.Contains(w.Body.String(), service.ErrNoCompletedBackup.Error()) {
			t.Errorf("%s: %d %s", body, w.Code, w.Body.String())
		}
	}
}

// Studio says, before the click, which backup a restore with nothing chosen
// goes back to; the answer comes from the same rule the restore uses.
func TestBackupListNamesTheBackupALatestRestoreGoesBackTo(t *testing.T) {
	r, store, mock := fullRouter(t)
	seedInstance(store, mock)
	var body map[string]any
	get := func() {
		body = nil
		w := doRequest(r, "GET", "/api/provision/test-db/backup/list", "")
		if w.Code != 200 {
			t.Fatalf("list: %d %s", w.Code, w.Body.String())
		}
		_ = json.Unmarshal(w.Body.Bytes(), &body)
	}
	get()
	if v, ok := body["latestBackup"]; !ok || v != nil {
		t.Fatalf("no completed backup must be said as null: %v", body)
	}
	for name, status := range map[string]map[string]interface{}{
		"old":     {"phase": "completed", "backupId": "b-old", "startedAt": "2026-12-20T06:00:00Z", "stoppedAt": "2026-12-20T06:01:00Z"},
		"newest":  {"phase": "completed", "backupId": "b-new", "startedAt": "2026-12-20T07:39:53Z", "stoppedAt": "2026-12-20T07:40:20Z"},
		"running": {"phase": "started", "startedAt": "2026-12-20T07:50:00Z"},
	} {
		b := k8s.BuildManualBackup(domain.NewInfraNames("test-db"), "org1-test-db", name)
		_ = unstructured.SetNestedMap(b.Object, status, "status")
		mock.CRDs["org1-test-db/"+name] = b
	}
	get()
	latest, _ := body["latestBackup"].(map[string]any)
	if latest["id"] != "newest" || latest["at"] != "2026-12-20T07:40:20Z" {
		t.Fatalf("latestBackup = %v", body["latestBackup"])
	}
}
