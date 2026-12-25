//go:build integration

package service

import (
	"context"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgready"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/docker/docker/client"
	"github.com/testcontainers/testcontainers-go"
	tclocalstack "github.com/testcontainers/testcontainers-go/modules/localstack"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// startArchivingPostgres boots a postgres:17 container with /walarchive
// pre-created (owned by postgres) and archive_mode enabled, restarting once so
// the settings take effect. Returns the container handle and its container ID.
// Extracted so the PITR tests share one setup path with low cognitive load.
func startArchivingPostgres(ctx context.Context, t *testing.T, pgPwd string) (testcontainers.Container, string) {
	t.Helper()
	if err := imagepull.EnsureLocal(ctx, testimages.Postgres17); err != nil {
		t.Fatal(err)
	}
	pgC, err := containerstart.Start(ctx, func() (testcontainers.Container, error) {
		return testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{
				Image: testimages.Postgres17,
				Env: map[string]string{
					"POSTGRES_DB":       "app",
					"POSTGRES_USER":     "postgres",
					"POSTGRES_PASSWORD": pgPwd,
				},
				ExposedPorts: []string{"5432/tcp"},
				WaitingFor:   pgready.Strategy(),
			},
			Started: true,
		})
	}, containerstart.Terminate)
	if err != nil {
		t.Fatalf("start source postgres: %v", err)
	}
	t.Cleanup(func() { pgC.Terminate(ctx) })
	srcID := pgC.GetContainerID()

	mkdir := exec.CommandContext(ctx, "docker", "exec", "-u", "0", srcID,
		"sh", "-c", "mkdir -p /walarchive && chown postgres:postgres /walarchive && chmod 700 /walarchive")
	if out, err := mkdir.CombinedOutput(); err != nil {
		t.Fatalf("mkdir /walarchive: %v: %s", err, out)
	}
	for _, sql := range []string{
		"ALTER SYSTEM SET wal_level = 'replica';",
		"ALTER SYSTEM SET archive_mode = 'on';",
		"ALTER SYSTEM SET archive_command = 'cp %p /walarchive/%f';",
	} {
		if err := dockerExecPSQL(ctx, srcID, pgPwd, sql); err != nil {
			t.Fatalf("alter system %q: %v", sql, err)
		}
	}
	restartPostgres(ctx, t, pgC)
	if err := dockerExecPSQL(ctx, srcID, pgPwd, "CHECKPOINT"); err != nil {
		t.Fatalf("pre-backup checkpoint: %v", err)
	}
	return pgC, srcID
}

// restartPostgres stops then starts the container and waits for it to settle,
// used after ALTER SYSTEM changes that require a restart.
func restartPostgres(ctx context.Context, t *testing.T, pgC testcontainers.Container) {
	t.Helper()
	if err := pgC.Stop(ctx, nil); err != nil {
		t.Fatalf("stop postgres for restart: %v", err)
	}
	if err := pgC.Start(ctx); err != nil {
		t.Fatalf("start postgres after restart: %v", err)
	}
	time.Sleep(3 * time.Second)
}

// newLocalStackUploader starts a LocalStack S3 container, builds an uploader
// pointed at it, and creates the named bucket. Returns the ready uploader.
func newLocalStackUploader(ctx context.Context, t *testing.T, bucket string) *AWSS3Uploader {
	t.Helper()
	if err := imagepull.EnsureLocal(ctx, testimages.Localstack37); err != nil {
		t.Fatal(err)
	}
	lsC, err := containerstart.Start(ctx, func() (*tclocalstack.LocalStackContainer, error) {
		return tclocalstack.Run(ctx, testimages.Localstack37,
			testcontainers.WithEnv(map[string]string{"SERVICES": "s3"}))
	}, containerstart.Terminate)
	if err != nil {
		t.Fatalf("start localstack: %v", err)
	}
	t.Cleanup(func() { lsC.Terminate(ctx) })
	lsHost, _ := lsC.Host(ctx)
	lsPort, _ := lsC.MappedPort(ctx, "4566/tcp")
	endpoint := fmt.Sprintf("http://%s:%s", lsHost, lsPort.Port())

	uploader, err := NewAWSS3Uploader(ctx, AWSS3UploaderConfig{
		AccessKeyID: "test", SecretAccessKey: "test", Region: "us-east-1",
		Endpoint: endpoint, UsePathStyle: true,
	})
	if err != nil {
		t.Fatalf("uploader: %v", err)
	}
	if _, err := uploader.client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(bucket)}); err != nil {
		t.Fatalf("create bucket: %v", err)
	}
	return uploader
}

// newRestoreAdapter wires a DockerBackupAdapter with a real docker SDK runner +
// real docker client for restore, backed by a filesystem instance store and an
// in-memory record store. Returns the adapter and its store.
func newRestoreAdapter(ctx context.Context, t *testing.T, uploader S3Uploader, bucket string) (*DockerBackupAdapter, *storage.FileSystemStore, *fakeVault) {
	t.Helper()
	store, _ := storage.NewFileSystemStore(t.TempDir())
	adapter, vault := newRestoreAdapterOn(t, uploader, bucket, store, &recordingSettings{}, &recordingHistory{})
	return adapter, store, vault
}

// newRestoreAdapterOn is newRestoreAdapter registering into the given
// platform store, carrying API settings through settings.
func newRestoreAdapterOn(t *testing.T, uploader S3Uploader, bucket string, store storage.InstanceStore, settings storage.RestoredSettingsStore, history MigrationHistoryCopier) (*DockerBackupAdapter, *fakeVault) {
	t.Helper()
	dockerSDK, err := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		t.Fatalf("docker SDK client: %v", err)
	}
	t.Cleanup(func() { dockerSDK.Close() })
	runner := NewDockerBackupRunner(dockerSDK)

	realDocker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Fatalf("real docker client: %v", err)
	}
	records := &fakeBackupRecordStore{}

	adapter := NewDockerBackupAdapter(DockerBackupAdapterConfig{
		Runner: runner, Uploader: uploader, Records: records,
		Bucket: bucket, KeyPrefix: "backups/", Instances: store,
	})
	adapter.SetDockerClient(realDocker)
	adapter.SetStreamer(NewDockerStreamer(dockerSDK))

	// A restore ends in the shared registration path (EXC-366): real role
	// SQL inside the restored container, real vault writes, real row.
	vault := newFakeVault()
	registrar := NewProvisioningService(store, provisioner.NewFactory(), nil)
	registrar.SetDockerClient(realDocker)
	registrar.SetOrgStore(testOrgs())
	setOrgTier(registrar, "org", domain.Standard)
	registrar.SetVault(vault)
	registrar.SetRestoredSettings(settings)
	registrar.SetMigrationHistory(history)
	adapter.SetProjectRegistrar(registrar)
	// The restored container is sized by the restore plan; Free's sizing,
	// one copy as a single host runs (ADR 0038).
	free, err := config.GetTierConfig(domain.Free)
	if err != nil {
		t.Fatalf("free tier: %v", err)
	}
	adapter.SetRestorePlanSource(&fakeRestorePlans{plan: RestorePlan{Tier: domain.Free, Config: free}})
	// A restore completes only once the recovered database has answered a
	// query with the credentials registration filed (EXC-401). This is the
	// production probe against the live restored container.
	adapter.SetDatabaseProbe(&liveDatabaseProbe{t: t, vault: vault})
	return adapter, vault
}

// newRestoreAdapterWithProbe is newRestoreAdapter for tests that need to
// steer the probe — a restore whose database refuses the filed credentials.
func newRestoreAdapterWithProbe(ctx context.Context, t *testing.T, uploader S3Uploader, bucket string) (*DockerBackupAdapter, *storage.FileSystemStore, *fakeVault, *liveDatabaseProbe) {
	t.Helper()
	adapter, store, vault := newRestoreAdapter(ctx, t, uploader, bucket)
	probe := &liveDatabaseProbe{t: t, vault: vault}
	adapter.SetDatabaseProbe(probe)
	return adapter, store, vault, probe
}

// waitForSmokeRows polls the restored container until `SELECT id FROM smoke
// ORDER BY id` matches wantRows, or fails after the deadline dumping diagnostics.
func waitForSmokeRows(ctx context.Context, t *testing.T, containerID, password, label, wantRows string, timeout time.Duration) {
	t.Helper()
	if waitForQueryOK(ctx, containerID, password, "SELECT id FROM smoke ORDER BY id", wantRows, timeout) {
		return
	}
	logs, _ := exec.CommandContext(ctx, "docker", "logs", "--tail", "60", containerID).CombinedOutput()
	t.Logf("=== %s container logs (tail=60) ===\n%s", label, string(logs))
	t.Fatalf("PITR (%s) did not reach target rows=%q", label, wantRows)
}

// waitForQueryResult polls a query until its trimmed output equals want, failing
// the test (with the last output) once timeout elapses.
func waitForQueryResult(ctx context.Context, t *testing.T, containerID, password, query, want string, timeout time.Duration) {
	t.Helper()
	if waitForQueryOK(ctx, containerID, password, query, want, timeout) {
		return
	}
	t.Fatalf("query %q never returned %q within %s", query, want, timeout)
}

// waitForQueryOK runs query repeatedly until its trimmed stdout equals want or
// the timeout elapses, returning whether it matched. Shared poll loop so the
// public wait helpers stay flat.
func waitForQueryOK(ctx context.Context, containerID, password, query, want string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		got, err := dockerExecPSQLQuery(ctx, containerID, password, query)
		if err == nil && strings.TrimSpace(got) == want {
			return true
		}
		time.Sleep(2 * time.Second)
	}
	return false
}
