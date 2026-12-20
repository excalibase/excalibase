package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func documentRealtimeRouter(t *testing.T, walLevel string, inst *domain.DatabaseInstance) *chi.Mux {
	t.Helper()
	return documentRealtimeRouterOn(t, walLevel, inst, k8s.NewMockClient())
}

func documentRealtimeRouterOn(t *testing.T, walLevel string, inst *domain.DatabaseInstance, mock *k8s.MockClient) *chi.Mux {
	t.Helper()
	store, _ := storage.NewFileSystemStore(t.TempDir())
	mock.ExecAnswer = func(cmd []string) (string, error) {
		if strings.Contains(strings.Join(cmd, " "), "SHOW wal_level") {
			return walLevel + "\n", nil
		}
		return "", nil
	}
	svc := service.NewProvisioningService(store, provisioner.NewFactory(), mock)
	svc.SetFeatures(features.NewStatic())
	if err := store.Create(inst); err != nil {
		t.Fatal(err)
	}
	cluster := k8s.BuildPostgreSQLCluster(k8s.PostgreSQLClusterOpts{Infra: inst.Infra, ProjectID: inst.ProjectID, Namespace: inst.Namespace,
		Tier: config.TierConfig{Instances: 1, StorageSize: "5Gi", Memory: "512Mi", CPU: "0.5"}})
	cluster.Object["status"] = map[string]interface{}{"currentPrimary": inst.Infra.PostgresPrimaryPod()}
	if err := mock.ApplyCRD(context.Background(), k8s.CNPGClusterGVR, inst.Namespace, cluster); err != nil {
		t.Fatal(err)
	}
	h := NewProvisioningHandler(svc, nil)
	r := chi.NewRouter()
	r.Post("/api/provision/{projectId}/documentdb/realtime", h.EnableDocumentDBRealtime)
	return r
}

func postDocumentRealtime(r *chi.Mux, projectID, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/provision/"+projectID+"/documentdb/realtime", strings.NewReader(body)))
	return w
}

func realtimeDocumentProject(projectID string) *domain.DatabaseInstance {
	inst := activeK8sProject(projectID, "17")
	inst.DocumentDB = true
	domain.BackfillInfra(inst)
	return inst
}

func TestDocumentDBRealtimeRefusesAProjectWithoutDocuments(t *testing.T) {
	inst := realtimeDocumentProject("rt-1")
	inst.DocumentDB = false
	w := postDocumentRealtime(documentRealtimeRouter(t, "logical", inst), "rt-1", "")
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "DocumentDB project") {
		t.Fatalf("status %d body %s", w.Code, w.Body.String())
	}
}

func TestDocumentDBRealtimeNamesAClusterThatDoesNotDecodeLogically(t *testing.T) {
	w := postDocumentRealtime(documentRealtimeRouter(t, "replica", realtimeDocumentProject("rt-2")), "rt-2", `{"confirmRestart":true}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "wal_level") {
		t.Fatalf("status %d body %s", w.Code, w.Body.String())
	}
}

func TestDocumentDBRealtimeRefusesAMalformedBody(t *testing.T) {
	w := postDocumentRealtime(documentRealtimeRouter(t, "logical", realtimeDocumentProject("rt-3")), "rt-3", `{"confirmRestart":`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status %d body %s", w.Code, w.Body.String())
	}
}

func TestDocumentDBRealtimeSaysWhetherTheDatabaseRestarted(t *testing.T) {
	w := httptest.NewRecorder()
	writeJSON(w, service.DocumentDBRealtimeResult{Restarted: true})
	if strings.TrimSpace(w.Body.String()) != `{"restarted":true}` {
		t.Fatalf("body %s", w.Body.String())
	}
}

func TestDocumentDBRealtimeStatusNamesTheRestartItNeeds(t *testing.T) {
	if got := documentDBRealtimeStatus(service.ErrDocumentDBRealtimeNeedsRestart); got != http.StatusConflict {
		t.Fatalf("status %d", got)
	}
}

func TestDocumentDBRealtimeHidesAnInternalFailure(t *testing.T) {
	r := documentRealtimeRouter(t, "logical", realtimeDocumentProject("rt-5"))
	w := postDocumentRealtime(r, "rt-6", "")
	if w.Code < http.StatusBadRequest || strings.Contains(w.Body.String(), "rt-6/") {
		t.Fatalf("status %d body %s", w.Code, w.Body.String())
	}
	if got := documentDBRealtimeStatus(errors.New("psql: connection refused")); got != http.StatusInternalServerError {
		t.Fatalf("status %d", got)
	}
}

// A full cluster answers the set-up as it answers a new database: 400 and the short reason.
func TestDocumentDBRealtimeOnAFullClusterAnswersTheReason(t *testing.T) {
	mock := k8s.NewMockClient()
	mock.Capacity = fullCluster()
	mock.Capacity.RequestedCPUMilli = mock.Capacity.AllocatableCPUMilli
	w := postDocumentRealtime(documentRealtimeRouterOn(t, "logical", realtimeDocumentProject("rt-7"), mock), "rt-7", "")
	if w.Code != http.StatusBadRequest || strings.TrimSpace(w.Body.String()) != capacityAnswer {
		t.Fatalf("answered %d %s, want 400 %s", w.Code, w.Body.String(), capacityAnswer)
	}
}
