package main

import (
	"context"
	"errors"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	"github.com/excalibase/provisioning-poc/pkg/vault"
)

func TestDocumentBrowserNeedsKubernetesOrAnEngineAndAVault(t *testing.T) {
	instances := fakestore.NewInstances()
	v, err := vault.NewWithStore(vault.NewMemoryStore())
	if err != nil {
		t.Fatalf("vault: %v", err)
	}
	if buildDocumentBrowser(nil, nil, v, instances) != nil {
		t.Error("mounted without Kubernetes or an engine")
	}
	if buildDocumentBrowser(k8s.NewMockClient(), nil, nil, instances) != nil {
		t.Error("mounted without a vault")
	}
	if buildDocumentBrowser(k8s.NewMockClient(), nil, v, instances) == nil {
		t.Error("not mounted with Kubernetes and a vault")
	}
	// EXC-576: a single host reaches its gateways through the engine.
	if buildDocumentBrowser(nil, &stubEngine{}, v, instances) == nil {
		t.Error("not mounted with an engine and a vault")
	}
}

// EXC-531: the export reaches a DocumentDB project's documents through the
// same gateway login as the browser, wherever the browser is mounted.
func TestSnapshotsExportDocumentsWhereverTheBrowserCanReachThem(t *testing.T) {
	instances := fakestore.NewInstances()
	if buildSnapshotService(config.AppConfig{}, nil, instances, nil, nil).ExportsDocuments() {
		t.Error("documents exported without a gateway connector")
	}
	v, err := vault.NewWithStore(vault.NewMemoryStore())
	if err != nil {
		t.Fatalf("vault: %v", err)
	}
	connector := buildDocumentConnector(k8s.NewMockClient(), nil, v, instances)
	if !buildSnapshotService(config.AppConfig{}, nil, instances, k8s.NewMockClient(), connector).ExportsDocuments() {
		t.Error("documents not exported with a gateway connector")
	}
}

// stubEngine stands for a container engine the wiring only holds.
type stubEngine struct{ provisioner.DockerClient }

// EXC-576: the gateway watch runs only where single-host DocumentDB does.
func TestTheGatewayWatchRunsOnlyForSingleHostDocumentDB(t *testing.T) {
	for _, tc := range []struct {
		mode    string
		enabled bool
		want    bool
	}{{"docker", true, true}, {"docker", false, false}, {"k8s", true, false}, {"", true, false}} {
		cfg := config.AppConfig{ProvisionerMode: tc.mode, DocumentDBEnabled: tc.enabled}
		if got := documentDBGatewayWatchWanted(cfg); got != tc.want {
			t.Errorf("mode %q enabled %v: watch %v, want %v", tc.mode, tc.enabled, got, tc.want)
		}
	}
}

func TestSingleHostEndpointsAreDescribedOnlyOnASingleHost(t *testing.T) {
	instances := fakestore.NewInstances()
	if buildSingleHostEndpoints(config.AppConfig{ProvisionerMode: "k8s"}, instances, &stubEngine{}) != nil {
		t.Error("described on Kubernetes")
	}
	if buildSingleHostEndpoints(config.AppConfig{ProvisionerMode: "docker"}, instances, nil) != nil {
		t.Error("described without an engine")
	}
	if buildSingleHostEndpoints(config.AppConfig{ProvisionerMode: "docker"}, instances, &stubEngine{}) == nil {
		t.Error("not described on a single host")
	}
}

func TestSnapshotsSpoolWhereTheConfigSays(t *testing.T) {
	cfg := config.AppConfig{SnapshotSpoolPath: "/var/spool/snapshots/spool"}
	if got := buildSnapshotService(cfg, nil, fakestore.NewInstances(), nil, nil).SpoolDir(); got != cfg.SnapshotSpoolPath {
		t.Errorf("spool = %q, want %q", got, cfg.SnapshotSpoolPath)
	}
}

func TestAStartupEmptiesTheSnapshotSpool(t *testing.T) {
	dir := t.TempDir()
	stale := filepath.Join(dir, ".snapshot-9")
	if err := os.WriteFile(stale, []byte("left by a crash"), 0o600); err != nil {
		t.Fatal(err)
	}
	buildSnapshotService(config.AppConfig{SnapshotSpoolPath: dir}, nil, fakestore.NewInstances(), nil, nil)
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("the crash leftover survived startup: %v", err)
	}
}

// recordingLocks stands for the store's lifecycle lock pool and notes each key taken.
type recordingLocks struct{ taken []int64 }

func (r *recordingLocks) lock(key int64) storage.LeaderLock { return recordedLock{r: r, key: key} }

type recordedLock struct {
	r   *recordingLocks
	key int64
}

func (l recordedLock) Acquire(context.Context) (storage.LeaderLease, bool, error) {
	l.r.taken = append(l.r.taken, l.key)
	return recordedLease{}, true, nil
}

type recordedLease struct{}

func (recordedLease) Release(context.Context) error { return nil }
func (recordedLease) Valid(context.Context) bool    { return true }

// Exports lock on the lifecycle pool when the platform has a database, never
// on this process alone (replicas) and never on the main pool.
func TestAnExportTakesItsLockFromTheLifecyclePoolWhenThereIsAPlatformDatabase(t *testing.T) {
	instances := fakestore.NewInstances()
	_ = instances.Create(&domain.DatabaseInstance{ProjectID: "p1", Namespace: "ns", Status: "ACTIVE", DatabaseName: "app"})
	mock := k8s.NewMockClient()
	mock.ExecOutput["ns/p1-postgres-1"] = "dump"
	locks := &recordingLocks{}
	svc := buildSnapshotService(config.AppConfig{PlatformDBMaxConns: 20}, locks.lock, instances, mock, nil)

	export, err := svc.PrepareSnapshot(context.Background(), "p1", domain.SnapshotExportRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if err := export.WriteTo(context.Background(), io.Discard); err != nil {
		t.Fatal(err)
	}
	if len(locks.taken) != 1 {
		t.Errorf("the lifecycle pool was asked for %d locks, want 1", len(locks.taken))
	}
}

func TestExportsRunAtMostAQuarterOfThePlatformPoolAtOnce(t *testing.T) {
	for pool, want := range map[int]int{20: 5, 8: 2, 3: 1, 0: 1} {
		if got := snapshotExportCap(pool); got != want {
			t.Errorf("pool %d: cap %d, want %d", pool, got, want)
		}
	}
}

// heldDump keeps a dump running until released.
type heldDump struct {
	*k8s.MockClient
	started chan struct{}
	release chan struct{}
}

func (h heldDump) StreamExecInPod(ctx context.Context, _, _, _ string, _ []string, _ io.Reader, _ io.Writer) error {
	h.started <- struct{}{}
	select {
	case <-h.release:
	case <-ctx.Done():
	}
	return nil
}

func TestTheBuiltSnapshotServiceHoldsDumpsToTheExportCap(t *testing.T) {
	instances := fakestore.NewInstances()
	for _, id := range []string{"p1", "p2"} {
		_ = instances.Create(&domain.DatabaseInstance{ProjectID: id, Namespace: "ns-" + id, Status: "ACTIVE", DatabaseName: "app"})
	}
	client := heldDump{MockClient: k8s.NewMockClient(), started: make(chan struct{}, 2), release: make(chan struct{})}
	svc := buildSnapshotService(config.AppConfig{PlatformDBMaxConns: 4}, (&recordingLocks{}).lock, instances, client, nil)
	prepare := func(id string) *service.SnapshotExport {
		export, err := svc.PrepareSnapshot(context.Background(), id, domain.SnapshotExportRequest{})
		if err != nil {
			t.Fatal(err)
		}
		return export
	}
	first, second := prepare("p1"), prepare("p2")
	done := make(chan error, 1)
	go func() { done <- first.WriteTo(context.Background(), io.Discard) }()
	<-client.started
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := second.WriteTo(ctx, io.Discard); !errors.Is(err, service.ErrTooManyExports) {
		t.Errorf("a second dump on a pool of 4 got %v, want ErrTooManyExports", err)
	}
	close(client.release)
	<-done
}

// Only Kubernetes databases are held by the disk guard, so only there is a hold to read.
func TestTheDocumentBrowserReadsTheDiskHoldOnKubernetes(t *testing.T) {
	if documentHold(k8s.NewMockClient(), nil, nil) == nil {
		t.Fatal("no hold is read on Kubernetes")
	}
	if documentHold(nil, &stubEngine{}, nil) != nil || documentHold(k8s.NewMockClient(), &stubEngine{}, nil) != nil {
		t.Fatal("a single host has no hold to read")
	}
}
