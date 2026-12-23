package main

import (
	"context"
	"os"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

type noCopies struct{ *k8s.MockClient }

func (noCopies) DatabaseContainerStates(context.Context, string) ([]k8s.ContainerCrash, error) {
	return nil, nil
}

// noProjects is the platform store the other samplers list: none of them is under test here.
type noProjects struct{ tablePlatformStore }

func (*noProjects) FindAll() ([]*domain.DatabaseInstance, error) { return nil, nil }

// EXC-1202: the sampler the server starts is the one that says a database is down.
func TestTheMetricsLoopWatchesForADownDatabase(t *testing.T) {
	store := fakestore.NewInstances()
	if err := store.Create(&domain.DatabaseInstance{ProjectID: "p1", OrgID: "o1", Namespace: "o1-p1",
		Infra: domain.NewInfraNames("p1"), DBType: domain.PostgreSQL, DeploymentMode: domain.ModeK8s, Status: "ACTIVE"}); err != nil {
		t.Fatal(err)
	}
	client := noCopies{k8s.NewMockClient()}
	// The cluster is there and says nothing about why it runs no copy.
	cluster := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "postgresql.cnpg.io/v1", "kind": "Cluster",
		"metadata": map[string]any{"name": "p1-postgres", "namespace": "o1-p1"}}}
	if err := client.ApplyCRD(context.Background(), k8s.CNPGClusterGVR, "o1-p1", cluster); err != nil {
		t.Fatal(err)
	}
	metrics := service.NewMetricsService(store, client, t.TempDir())
	alerts := service.NewAlertingService(t.TempDir())
	wireMetricsHistory(config.AppConfig{}, &noProjects{}, client, metrics, alerts, nil, nil)()

	// Five looks, the number a down needs; the loop itself is stopped.
	for range 5 {
		metrics.SampleAll(context.Background())
	}

	states, err := alerts.DatabaseStates(context.Background())
	if err != nil || states["p1"] != domain.DatabaseDown {
		t.Fatalf("states %v, %v", states, err)
	}
}

// Every read that shows a database is given the states.
func TestEveryProjectReadIsGivenTheDatabaseStates(t *testing.T) {
	body, err := readWiringSource()
	if err != nil {
		t.Fatalf("read the wiring source: %v", err)
	}
	for _, call := range []string{"wireProjectMarks(provHandler, adminHandler, adminConsole,",
		"projects.SetDatabaseStates(alerts.DatabaseStates)", "staff.SetDatabaseStates(alerts.DatabaseStates)",
		"console.SetDatabaseStates(alerts.DatabaseStates)", "replicas.SetDatabaseStates(alerts.DatabaseStates)",
		"containers.SetDatabaseStates(alerts.DatabaseStates)"} {
		if !strings.Contains(string(body), call) {
			t.Errorf("not wired: %s", call)
		}
	}
}

// The mail drops what is no longer open: it has to read every open alert, a project's included.
func TestTheStaffAlertMailReadsProjectAlertsAsOpenOnes(t *testing.T) {
	source, err := os.ReadFile("wal_archive_wiring.go")
	if err != nil || !strings.Contains(string(source), "config.OpenAlerts = alerts.OpenAlertKeys") {
		t.Errorf("the mail reads platform alerts only: %v", err)
	}
}
