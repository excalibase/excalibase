package k8s

import (
	"encoding/json"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const (
	testCronSchedule = "0 2 * * *"
)

func TestBuildPostgreSQLClusterFree(t *testing.T) {
	obj := BuildPostgreSQLCluster(PostgreSQLClusterOpts{
		ProjectID: "test-db", Infra: domain.NewInfraNames("test-db"),
		Namespace: "org-test-db",
		Tier:      config.TierConfig{Instances: 1, StorageSize: "5Gi", Memory: "512Mi", CPU: "0.5"},
	})

	spec := obj.Object["spec"].(map[string]interface{})

	if spec["instances"] != int64(1) {
		t.Errorf("instances: got %v", spec["instances"])
	}

	monitoring := spec["monitoring"].(map[string]interface{})
	if monitoring["enablePodMonitor"] != false {
		t.Error("FREE tier should have enablePodMonitor=false")
	}

	meta := obj.Object["metadata"].(map[string]interface{})
	if meta["name"] != "test-db-postgres" {
		t.Errorf("name: got %v", meta["name"])
	}
}

func TestBuildPostgreSQLClusterStandard(t *testing.T) {
	obj := BuildPostgreSQLCluster(PostgreSQLClusterOpts{
		ProjectID: "duke-db", Infra: domain.NewInfraNames("duke-db"),
		Namespace: "exca-duke-db",
		Tier:      config.TierConfig{Instances: 3, StorageSize: "50Gi", Memory: "4Gi", CPU: "2"},
		Backup:    &BackupOpts{Schedule: testCronSchedule, RetentionDays: 30},
		Parameters: map[string]string{
			"work_mem":         "16MB",
			"random_page_cost": "1.1",
		},
		Tags: map[string]string{"owner": "duke", "env": "demo"},
	})

	spec := obj.Object["spec"].(map[string]interface{})

	// STANDARD tier: 3 instances. enablePodMonitor stays false at the CRD
	// level because the operator's PodMonitor reconciler crashes when the
	// Prometheus operator's CRDs exist but Prometheus isn't actually
	// scraping the project namespace.
	if spec["instances"] != int64(3) {
		t.Errorf("instances: got %v", spec["instances"])
	}

	monitoring := spec["monitoring"].(map[string]interface{})
	if monitoring["enablePodMonitor"] != false {
		t.Error("enablePodMonitor must be false to avoid CNPG operator panic")
	}

	if barmanPlugin(t, obj) == nil {
		t.Fatal("backups should archive through the Barman Cloud plugin")
	}

	pg := spec["postgresql"].(map[string]interface{})
	params := pg["parameters"].(map[string]interface{})
	if params["work_mem"] != "16MB" || params["random_page_cost"] != "1.1" {
		t.Errorf("tenant parameters: got %v", params)
	}

	// Tags as labels
	meta := obj.Object["metadata"].(map[string]interface{})
	labels := meta["labels"].(map[string]interface{})
	if labels["owner"] != "duke" {
		t.Errorf("label owner: got %v", labels["owner"])
	}
}

func TestBuildPostgreSQLClusterJSON(t *testing.T) {
	obj := BuildPostgreSQLCluster(PostgreSQLClusterOpts{
		ProjectID: "json-test", Infra: domain.NewInfraNames("json-test"),
		Namespace: "ns",
		Tier:      config.TierConfig{Instances: 1, StorageSize: "5Gi", Memory: "512Mi", CPU: "0.5"},
	})

	// Must be valid JSON (serializable)
	_, err := json.Marshal(obj.Object)
	if err != nil {
		t.Fatalf("CRD not serializable to JSON: %v", err)
	}
}

func TestFirstScheduledBackupStartsImmediately(t *testing.T) {
	builders := map[bool]func(domain.InfraNames, string, string) (*unstructured.Unstructured, error){
		false: BuildScheduledBackup,
		true:  BuildFirstScheduledBackup,
	}
	for want, build := range builders {
		obj, err := build(domain.NewInfraNames("duke-db"), "exca-duke-db", testCronSchedule)
		if err != nil {
			t.Fatalf("build: %v", err)
		}
		if got := obj.Object["spec"].(map[string]interface{})["immediate"]; got != want {
			t.Errorf("immediate: got %v, want %v", got, want)
		}
	}
}

func TestBuildScheduledBackup(t *testing.T) {
	obj, err := BuildScheduledBackup(domain.NewInfraNames("duke-db"), "exca-duke-db", testCronSchedule)
	if err != nil {
		t.Fatalf("BuildScheduledBackup: %v", err)
	}

	meta := obj.Object["metadata"].(map[string]interface{})
	if meta["name"] != "duke-db-postgres-backup" {
		t.Errorf("name: got %v", meta["name"])
	}

	spec := obj.Object["spec"].(map[string]interface{})
	if spec["schedule"] != "0 0 2 * * *" {
		t.Errorf("schedule: got %v", spec["schedule"])
	}

	cluster := spec["cluster"].(map[string]interface{})
	if cluster["name"] != "duke-db-postgres" {
		t.Errorf("cluster name: got %v", cluster["name"])
	}
}
