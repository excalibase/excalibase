package provisioner

import (
	"context"
	"errors"
	"strings"
	"testing"

	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/engine"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/yaml"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const pinnedDocumentWatcher = "excalibase/excalibase-watcher-go:main-b1e6eae@sha256:" +
	"d22c859ef7ae3ae26b9d0f1d457109dad1bdb337ab1af5cb793201cd6f9d0157"

func deployDocumentWatcher(t *testing.T) (*k8s.MockClient, *PostgreSQLProvisioner) {
	t.Helper()
	mock := k8s.NewMockClient()
	prov := NewPostgreSQLProvisioner(mock, watcherChartDir)
	prov.SetWatcherImage(pinnedWatcher)
	prov.SetDocumentWatcherImage(pinnedDocumentWatcher)
	if err := prov.DeployDocumentWatcher(context.Background(), watcherSpecForTest()); err != nil {
		t.Fatalf("DeployDocumentWatcher: %v", err)
	}
	return mock, prov
}

// renderedWatcherConfig is the config.yaml the chart hands the watcher, as the
// release's values render it.
func renderedWatcherConfig(t *testing.T, values map[string]interface{}) map[string]map[string]interface{} {
	t.Helper()
	chart, err := loader.Load(watcherChartDir)
	if err != nil {
		t.Fatalf("load chart: %v", err)
	}
	options := chartutil.ReleaseOptions{Name: documentWatcherReleaseName, Namespace: "org1-proj", IsInstall: true}
	renderValues, err := chartutil.ToRenderValues(chart, values, options, chartutil.DefaultCapabilities)
	if err != nil {
		t.Fatalf("render values: %v", err)
	}
	manifests, err := engine.Render(chart, renderValues)
	if err != nil {
		t.Fatalf("render chart: %v", err)
	}
	for name, manifest := range manifests {
		if !strings.HasSuffix(name, "configmap.yaml") {
			continue
		}
		var configMap corev1.ConfigMap
		if err := yaml.Unmarshal([]byte(manifest), &configMap); err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		var watcherConfig map[string]map[string]interface{}
		if err := yaml.Unmarshal([]byte(configMap.Data["config.yaml"]), &watcherConfig); err != nil {
			t.Fatalf("parse config.yaml: %v", err)
		}
		return watcherConfig
	}
	t.Fatal("the chart rendered no ConfigMap")
	return nil
}

func TestDocumentWatcherReadsTheDocumentDBDatabaseInDocumentMode(t *testing.T) {
	mock, _ := deployDocumentWatcher(t)
	values, ok := mock.HelmReleases["org1-proj/"+documentWatcherReleaseName]
	if !ok {
		t.Fatalf("no %s release: %v", documentWatcherReleaseName, mock.HelmReleases)
	}
	postgres := renderedWatcherConfig(t, values)["postgres"]
	want := map[string]interface{}{
		"mode":               "documentdb",
		"slot_name":          config.DocumentDBWatcherSlot,
		"publication_name":   config.DocumentDBWatcherPublication,
		"create_slot":        true,
		"create_publication": false,
		"capture_ddl":        false,
		"snapshot_mode":      "none",
		"names_bucket":       config.DocumentDBWatcherNamesBucket,
	}
	for key, value := range want {
		if postgres[key] != value {
			t.Errorf("postgres.%s = %v, want %v", key, postgres[key], value)
		}
	}
	url, _ := postgres["url"].(string)
	if !strings.Contains(url, "/"+config.DocumentDBDatabase+"?") || !strings.Contains(url, "sslmode=verify-full") {
		t.Errorf("url %q does not reach the DocumentDB database over verified TLS", url)
	}
	nats := renderedWatcherConfig(t, values)["nats"]
	if nats["subject_prefix"] != "cdc.proj" {
		t.Errorf("subject prefix %v, want the project's own", nats["subject_prefix"])
	}
}

// The row watcher keeps its own release, database and slot.
func TestDocumentWatcherIsASecondReleaseBesideTheRowWatcher(t *testing.T) {
	mock, prov := deployDocumentWatcher(t)
	if err := prov.DeployWatcher(context.Background(), watcherSpecForTest()); err != nil {
		t.Fatalf("DeployWatcher: %v", err)
	}
	rows := renderedWatcherConfig(t, mock.HelmReleases["org1-proj/"+watcherReleaseName])["postgres"]
	if _, set := rows["mode"]; set && rows["mode"] != "" {
		t.Fatalf("the row watcher runs in mode %v", rows["mode"])
	}
	if rows["slot_name"] == config.DocumentDBWatcherSlot {
		t.Fatal("both watchers share a slot")
	}
	documents := mock.HelmReleases["org1-proj/"+documentWatcherReleaseName]
	labels, _ := documents["podLabels"].(map[string]interface{})
	if labels[WatcherComponentLabel] != WatcherComponentValue {
		t.Fatalf("the document watcher lacks the label NATS admits: %v", labels)
	}
	image, _ := documents["image"].(map[string]interface{})
	if image["repository"] != "excalibase/excalibase-watcher-go" || !strings.HasPrefix(image["tag"].(string), "main-b1e6eae@sha256:") {
		t.Fatalf("image %v, want the pinned document watcher", image)
	}
}

func TestDocumentWatcherRefusesAnUnpinnedImage(t *testing.T) {
	mock := k8s.NewMockClient()
	prov := NewPostgreSQLProvisioner(mock, watcherChartDir)
	prov.SetWatcherImage(pinnedWatcher)
	err := prov.DeployDocumentWatcher(context.Background(), watcherSpecForTest())
	if !errors.Is(err, ErrDocumentWatcherImageUnset) {
		t.Fatalf("err %v, want a refusal: the row watcher's image may not know document mode", err)
	}
	if len(mock.HelmReleases) != 0 {
		t.Fatalf("installed anyway: %v", mock.HelmReleases)
	}
}

func TestStoppingReplicationStopsBothWatchers(t *testing.T) {
	mock, prov := deployDocumentWatcher(t)
	if err := prov.DeployWatcher(context.Background(), watcherSpecForTest()); err != nil {
		t.Fatalf("DeployWatcher: %v", err)
	}
	if err := prov.StopReplication(context.Background(), "org1-proj", "proj"); err != nil {
		t.Fatalf("StopReplication: %v", err)
	}
	if len(mock.HelmReleases) != 0 {
		t.Fatalf("a watcher still streams after the stop: %v", mock.HelmReleases)
	}
}

func TestRemovingTheDatabaseRemovesTheDocumentWatcher(t *testing.T) {
	mock, prov := deployDocumentWatcher(t)
	if err := prov.RemoveDatabase(context.Background(), "org1-proj", "proj"); err != nil {
		t.Fatalf("RemoveDatabase: %v", err)
	}
	if _, left := mock.HelmReleases["org1-proj/"+documentWatcherReleaseName]; left {
		t.Fatal("the document watcher outlived its database")
	}
}

func TestDocumentWatcherWithoutAChartInstallsNothing(t *testing.T) {
	mock := k8s.NewMockClient()
	prov := NewPostgreSQLProvisioner(mock, "")
	prov.SetDocumentWatcherImage(pinnedDocumentWatcher)
	if err := prov.DeployDocumentWatcher(context.Background(), watcherSpecForTest()); err != nil || len(mock.HelmReleases) != 0 {
		t.Fatalf("err %v releases %v", err, mock.HelmReleases)
	}
}

func TestDocumentWatcherRefusesAMalformedImage(t *testing.T) {
	mock := k8s.NewMockClient()
	prov := NewPostgreSQLProvisioner(mock, watcherChartDir)
	prov.SetDocumentWatcherImage("not a reference@@")
	err := prov.DeployDocumentWatcher(context.Background(), watcherSpecForTest())
	if err == nil || !strings.Contains(err.Error(), "DOCUMENTDB_WATCHER_IMAGE") || len(mock.HelmReleases) != 0 {
		t.Fatalf("err %v releases %v", err, mock.HelmReleases)
	}
}

func TestTheDocumentWatcherImageCheckNamesAMissingImage(t *testing.T) {
	prov := NewPostgreSQLProvisioner(k8s.NewMockClient(), watcherChartDir)
	if err := prov.DocumentWatcherImageSet(); !errors.Is(err, ErrDocumentWatcherImageUnset) {
		t.Fatalf("err %v", err)
	}
	prov.SetDocumentWatcherImage(pinnedDocumentWatcher)
	if err := prov.DocumentWatcherImageSet(); err != nil {
		t.Fatalf("a pinned image refused: %v", err)
	}
	if err := NewPostgreSQLProvisioner(k8s.NewMockClient(), "").DocumentWatcherImageSet(); err != nil {
		t.Fatalf("no watcher chart runs no watcher, so needs no image: %v", err)
	}
}
