//go:build integration

package service

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

const heldDocumentDBSeed = `SELECT documentdb_api.insert_one('shop', 'items', '{"sku": "a1", "qty": 3}');
SELECT documentdb_api.insert_one('shop', 'items', '{"sku": "b2", "qty": 5}');
SELECT documentdb_api.insert_one('shop', 'orders', '{"item": "a1"}');
CREATE TABLE plain_table (id int); INSERT INTO plain_table VALUES (1), (2), (3);
`

const heldDocumentDBCheck = `SELECT 'items=' || count(*) FROM documentdb_api.collection('shop', 'items');
SELECT 'orders=' || count(*) FROM documentdb_api.collection('shop', 'orders');
SELECT 'plain=' || count(*) FROM plain_table;
`

// EXC-944 on a real single-host DocumentDB: the held copy is a physical copy of the whole server that restores into
// a new database container with its collections and documents, and a copy that fails or outgrows the cap is
// recorded FAILED with no object stored.
//
// Run: go test -tags=integration ./internal/service/ -run TestAHeldBackupOfARealDocumentDBDatabase -v
func TestAHeldBackupOfARealDocumentDBDatabase(t *testing.T) {
	t.Parallel()
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Skipf("no docker daemon available: %v", err)
	}
	defer docker.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	suffix := time.Now().UnixNano() % 1_000_000
	sourceID, restoredID := fmt.Sprintf("it-dhb-%d", suffix), fmt.Sprintf("it-dhr-%d", suffix)
	prov := provisioner.NewDockerPostgreSQLProvisioner(docker)
	result, err := prov.Provision(ctx, domain.ProvisioningRequest{ProjectName: sourceID, DBType: domain.PostgreSQL, PostgresVersion: "17", DocumentDB: true},
		config.TierConfig{Memory: "1Gi", CPU: "1", Instances: 1}, func(domain.ProvisioningStage) {})
	t.Cleanup(func() {
		_ = prov.Deprovision(context.Background(), provisioner.DatabaseContainerName(sourceID), sourceID)
		_ = prov.Deprovision(context.Background(), provisioner.DatabaseContainerName(restoredID), restoredID)
	})
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	psql := func(t *testing.T, containerID, statements string) string {
		t.Helper()
		out, err := docker.ExecInContainerStdin(ctx, containerID, []string{"psql", "-U", "postgres", "-d", config.DocumentDBDatabase, "-tAq", "-v", "ON_ERROR_STOP=1", "-f", "-"}, statements)
		if err != nil {
			t.Fatalf("psql: %v: %s", err, out)
		}
		return out
	}
	psql(t, result.Namespace, heldDocumentDBSeed)
	streamer := NewContainerDumpStreamer(NewDockerStreamer(docker.RawClient()))
	write := func(t *testing.T, maxBytes int64) *heldFixture {
		f := newHeldFixture(t, true)
		f.writer.SetDumpStreamer(domain.ModeDocker, streamer)
		f.writer.SetMaxBytes(maxBytes)
		inst := heldDocumentDBInstance(domain.ModeDocker)
		inst.Namespace = result.Namespace
		if err := f.writer.Write(ctx, inst); err != nil {
			t.Fatal(err)
		}
		return f
	}

	t.Run("a whole copy restores its collections and documents", func(t *testing.T) {
		f := write(t, DefaultHeldBackupMaxBytes)
		if record := f.records.only(t); record.status != "COMPLETED" || record.size != int64(len(f.uploader.body)) {
			t.Fatalf("a whole copy completes: %+v", record)
		}
		restored := restoreHeldBaseBackup(ctx, t, docker, prov, restoredID, f.uploader.body)
		got := strings.Fields(psql(t, restored, heldDocumentDBCheck))
		if strings.Join(got, ",") != "items=2,orders=1,plain=3" {
			t.Fatalf("collections, documents and tables come back: %q", got)
		}
	})
	t.Run("a copy over the cap stores nothing", func(t *testing.T) {
		write(t, 4096).failedWithNoObject(t, "size cap")
	})
	t.Run("a server that refuses the copy stores nothing, and the same copy succeeds once it allows it", func(t *testing.T) {
		// The container exists and is running; only its access rules turn replication away.
		setReplicationAccess(ctx, t, docker, result.Namespace, false)
		refused := newHeldFixture(t, true)
		refused.writer.SetDumpStreamer(domain.ModeDocker, streamer)
		inst := heldDocumentDBInstance(domain.ModeDocker)
		inst.Namespace = result.Namespace
		if err := refused.writer.Write(ctx, inst); err != nil {
			t.Fatal(err)
		}
		refused.failedWithNoObject(t, "pg_basebackup")

		setReplicationAccess(ctx, t, docker, result.Namespace, true)
		control := write(t, DefaultHeldBackupMaxBytes)
		if record := control.records.only(t); record.status != "COMPLETED" || len(control.uploader.body) == 0 {
			t.Fatalf("the same container and path succeed without the refusal: %+v", record)
		}
	})
}

// setReplicationAccess puts a `reject` for local replication logins at the top of pg_hba.conf, or takes it out again,
// and reloads the server. The server keeps running either way.
func setReplicationAccess(ctx context.Context, t *testing.T, docker *provisioner.RealDockerClient, containerID string, allowed bool) {
	t.Helper()
	script := `f=$(psql -U postgres -d postgres -tAc 'SHOW hba_file') || exit 1
grep -v '^local replication all reject$' "$f" > "$f.held"
`
	if !allowed {
		script += `{ echo 'local replication all reject'; cat "$f.held"; } > "$f.next" && mv "$f.next" "$f"
`
	} else {
		script += `cat "$f.held" > "$f"
`
	}
	script += `rm -f "$f.held"; psql -U postgres -d postgres -tAc 'SELECT pg_reload_conf()'
`
	if out, err := docker.ExecInContainerStdin(ctx, containerID, []string{"sh", "-s"}, script); err != nil {
		t.Fatalf("set replication access (allowed=%v): %v: %s", allowed, err, out)
	}
}

// restoreHeldBaseBackup unpacks the copy as the data directory of a new DocumentDB container and starts it.
func restoreHeldBaseBackup(ctx context.Context, t *testing.T, docker *provisioner.RealDockerClient, prov *provisioner.DockerPostgreSQLProvisioner,
	projectID string, object []byte) string {
	t.Helper()
	copyTar := gunzipHeldCopy(t, object)
	ports, err := prov.DocumentDBPorts(ctx, projectID)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := provisioner.DocumentDBDatabaseSpec(projectID, "17", "app", "unused", "app", provisioner.ContainerLimits{}, ports)
	if err != nil {
		t.Fatal(err)
	}
	id, err := docker.CreateContainerSpec(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := prepareDataDir(ctx, docker, id, restoreContainerSpec{documentDB: true}); err != nil {
		t.Fatal(err)
	}
	if err := docker.CopyToContainer(ctx, id, provisioner.DocumentDBDataDir, bytes.NewReader(copyTar)); err != nil {
		t.Fatal(err)
	}
	if err := docker.StartContainer(ctx, id); err != nil {
		t.Fatal(err)
	}
	waitForRestoredServer(ctx, t, docker, id)
	return id
}

func gunzipHeldCopy(t *testing.T, object []byte) []byte {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(object))
	if err != nil {
		t.Fatalf("the object is one gzip stream: %v", err)
	}
	copyTar, err := io.ReadAll(gz)
	if err != nil {
		t.Fatalf("the object is one gzip stream: %v", err)
	}
	names := tarNames(t, copyTar)
	if !slices.Contains(names, "PG_VERSION") || !slices.ContainsFunc(names, func(name string) bool { return strings.HasPrefix(name, "pg_wal/") }) {
		t.Fatalf("the copy is a data directory with the WAL it needs: %v", names)
	}
	return copyTar
}

func waitForRestoredServer(ctx context.Context, t *testing.T, docker *provisioner.RealDockerClient, id string) {
	t.Helper()
	probe := []string{"psql", "-U", "postgres", "-d", "postgres", "-tAc", "SELECT 1"}
	deadline := time.Now().Add(3 * time.Minute)
	for {
		out, err := docker.ExecInContainerStdin(ctx, id, probe, "")
		if err == nil && strings.TrimSpace(out) == "1" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the restored server never came up: %v %s", err, out)
		}
		time.Sleep(time.Second)
	}
}

func tarNames(t *testing.T, data []byte) []string {
	t.Helper()
	var names []string
	reader := tar.NewReader(bytes.NewReader(data))
	for {
		header, err := reader.Next()
		if err == io.EOF {
			return names
		}
		if err != nil {
			t.Fatalf("the copy is one tar stream: %v", err)
		}
		names = append(names, header.Name)
	}
}
