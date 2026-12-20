package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

// mysqlResetRouter serves a MySQL project whose primary reports clients connected copies against one it waits for.
func mysqlResetRouter(t *testing.T, clients string) chi.Router {
	t.Helper()
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	mock := k8s.NewMockClient()
	mock.WildcardPodReady = true
	mock.ExecAnswer = func([]string) (string, error) {
		return "rpl_semi_sync_master_enabled\tON\nrpl_semi_sync_master_wait_for_slave_count\t1\nRpl_semi_sync_master_clients\t" + clients + "\n", nil
	}
	port := 3306
	if err := store.Create(&domain.DatabaseInstance{
		ProjectID: "test-db", OrgID: "org1", DBType: domain.MySQL, Tier: domain.Standard, Namespace: "org1-test-db",
		Status: "ACTIVE", Host: "h.local", Port: &port, DatabaseName: "app", Username: "admin",
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	cluster, err := k8s.BuildMySQLCluster(k8s.MySQLClusterOpts{ProjectID: "test-db", Namespace: "org1-test-db",
		Tier: config.TierConfig{Instances: 3, StorageSize: "5Gi", CPU: "0.5", Memory: "512Mi"}, Image: "mysql:8.4"})
	if err != nil {
		t.Fatal(err)
	}
	if err := mock.ApplyCRD(context.Background(), k8s.MOCOClusterGVR, "org1-test-db", cluster); err != nil {
		t.Fatal(err)
	}
	svc := service.NewProvisioningService(store, provisioner.NewFactory(provisioner.NewMySQLProvisioner(mock)), mock)
	svc.SetVault(newFakeVault())
	svc.SetCredentialVerifier(acceptingRoleVerifier{})
	h := NewProvisioningHandler(svc, &adminOrgStore{})
	h.SetInstanceStore(store)
	r := chi.NewRouter()
	r.Post("/api/provision/{projectId}/credentials/rotate", h.RotateCredentials)
	return r
}

// While copies are added the reset answers a conflict that says what to do, and nothing about the internals.
func TestResetWhileCopiesFillAnswersConflictAndTellsTheCustomerToTryLater(t *testing.T) {
	w := doRequest(mysqlResetRouter(t, "0"), "POST", "/api/provision/test-db/credentials/rotate", "")
	if w.Code != http.StatusConflict {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	body := strings.ToLower(w.Body.String())
	for _, want := range []string{"copies are being added", "try again when they are ready"} {
		if !strings.Contains(body, want) {
			t.Errorf("answer %q lacks %q", w.Body.String(), want)
		}
	}
	for _, leaked := range []string{"semi", "moco", "rpl_", "performance_schema"} {
		if strings.Contains(body, leaked) {
			t.Errorf("answer leaks %q: %s", leaked, w.Body.String())
		}
	}
}

// Control: the same route, project and pod once a copy is connected is not refused as a conflict.
func TestResetWhenACopyIsConnectedIsNotRefusedAsCopiesFilling(t *testing.T) {
	w := doRequest(mysqlResetRouter(t, "1"), "POST", "/api/provision/test-db/credentials/rotate", "")
	if w.Code == http.StatusConflict && strings.Contains(strings.ToLower(w.Body.String()), "copies are being added") {
		t.Fatalf("refused with a connected copy: %s", w.Body.String())
	}
}

// A statement that was sent but not seen to end is a try-again-later answer, and says it may have taken effect.
func TestAnUnconfirmedStatementAnswersServiceUnavailable(t *testing.T) {
	wrapped := fmt.Errorf("rotate auth_admin credential: %w", provisioner.ErrStatementUnconfirmed)
	if got := unavailableOr(wrapped, http.StatusInternalServerError); got != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503", got)
	}
	if !strings.Contains(safeError(wrapped), "may or may not have taken effect") {
		t.Errorf("answer %q does not say the change may have taken effect", safeError(wrapped))
	}
	if got := unavailableOr(errors.New("boom"), http.StatusInternalServerError); got != http.StatusInternalServerError {
		t.Errorf("an unrelated error answered %d", got)
	}
}

// A primary that takes no login right now is a try-again-later answer, and says that nothing was changed.
func TestAPrimaryThatDoesNotAnswerIsServiceUnavailable(t *testing.T) {
	if got := unavailableOr(fmt.Errorf("rotate: %w", provisioner.ErrPrimaryNotAnswering), http.StatusInternalServerError); got != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503", got)
	}
	if got := safeError(provisioner.ErrPrimaryNotAnswering); !strings.Contains(got, "nothing was changed") {
		t.Errorf("answer %q does not say that nothing was changed", got)
	}
}

// Every route that creates or changes a login answers the same conflict while copies fill.
func TestCopiesNotReadyIsAConflictOnEveryLoginRoute(t *testing.T) {
	err := fmt.Errorf("grant the statement digests: %w", service.ErrCopiesNotReady)
	if got := queryStatsStatus(err); got != http.StatusConflict {
		t.Errorf("query statistics answered %d", got)
	}
	if got := clusterChangeStatus(fmt.Errorf("create the read-only login: %w", service.ErrCopiesNotReady)); got != http.StatusConflict {
		t.Errorf("the read-only login answered %d", got)
	}
}
