package main

import (
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// EXC-1604: the metrics loop the server starts is the one that looks at the read replicas; on a single host nobody is asked.
func TestTheMetricsLoopAsksTheReadReplicas(t *testing.T) {
	if !loopAsksReplica(t, "k8s", 10*time.Second) {
		t.Error("the running loop never asked the replica")
	}
	if loopAsksReplica(t, singleHostMode, 200*time.Millisecond) {
		t.Error("a single host's replica was asked")
	}
}

// loopAsksReplica runs the metrics loop of a provisioner mode and says whether it asked the one running replica in time.
func loopAsksReplica(t *testing.T, mode string, within time.Duration) bool {
	t.Helper()
	store := fakestore.NewInstances()
	infra := domain.NewInfraNames("r1")
	if err := store.Create(&domain.DatabaseInstance{ProjectID: "r1", OrgID: "o1", Namespace: "o1-r1", Infra: infra, Kind: domain.KindReadReplica,
		SourceProjectID: "p1", DBType: domain.PostgreSQL, DeploymentMode: domain.ModeK8s, Status: "ACTIVE"}); err != nil {
		t.Fatal(err)
	}
	asked := make(chan struct{}, 1)
	kube := k8s.NewMockClient()
	kube.CRDs["o1-r1/"+infra.PostgresCluster()] = &unstructured.Unstructured{Object: map[string]any{"status": map[string]any{"currentPrimary": "r1-1"}}}
	kube.ExecAnswer = func(cmd []string) (string, error) {
		if strings.Contains(strings.Join(cmd, " "), "pg_stat_wal_receiver") {
			select {
			case asked <- struct{}{}:
			default:
			}
		}
		return "0|0|streaming", nil
	}
	alerts := service.NewAlertingService(t.TempDir())
	metrics := service.NewMetricsService(store, kube, t.TempDir())
	metrics.SetHistory(&tablePlatformStore{}, alerts)
	withReplicaCheck(metrics, config.AppConfig{ProvisionerMode: mode}, &noProjects{}, kube, service.NewProvisioningService(store, nil, kube), alerts, nil)
	defer metrics.StartSampler(t.Context(), alwaysLeader{}, 5*time.Millisecond)()
	select {
	case <-asked:
		return true
	case <-time.After(within):
		return false
	}
}
