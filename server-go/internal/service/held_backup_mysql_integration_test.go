//go:build integration

package service

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

const heldMySQLSeed = `CREATE TABLE kept (id INT PRIMARY KEY, note VARCHAR(64));
SET SESSION cte_max_recursion_depth = 5000;
INSERT INTO kept WITH RECURSIVE g(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM g WHERE n < 2000) SELECT n, MD5(n) FROM g;
CREATE TABLE audit (id INT);
CREATE TRIGGER kept_audit AFTER INSERT ON kept FOR EACH ROW INSERT INTO audit VALUES (NEW.id);
CREATE PROCEDURE kept_count() SELECT COUNT(*) FROM kept;
CREATE EVENT kept_tick ON SCHEDULE EVERY 1 DAY DISABLE DO DELETE FROM audit;
`

// EXC-944 on a real single-host MySQL: the held dump restores with routines, triggers and events, and a dump
// that fails or outgrows the cap is recorded FAILED with no object stored.
//
// Run: go test -tags=integration ./internal/service/ -run TestAHeldBackupOfARealMySQLDatabase -v
func TestAHeldBackupOfARealMySQLDatabase(t *testing.T) {
	t.Parallel()
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Skipf("no docker daemon available: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	projectID := fmt.Sprintf("it-myh-%d", time.Now().UnixNano()%1_000_000)
	mysqlProv := provisioner.NewDockerMySQLProvisioner(docker)
	result, err := mysqlProv.Provision(ctx, domain.ProvisioningRequest{ProjectName: projectID, DBType: domain.MySQL, DatabaseName: "shop"},
		config.TierConfig{Memory: "1Gi", CPU: "1", Instances: 1}, func(domain.ProvisioningStage) {})
	t.Cleanup(func() { _ = mysqlProv.RemoveData(context.Background(), projectID) })
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	rootSQL := func(t *testing.T, database, statements string) string {
		t.Helper()
		client := mysqlRootBatch()
		if database != "" {
			client = append(client, database)
		}
		out, err := docker.ExecInContainerStdin(ctx, result.Namespace, client, statements)
		if err != nil {
			t.Fatalf("mysql %s: %v: %s", database, err, out)
		}
		return out
	}
	rootSQL(t, "shop", heldMySQLSeed)
	streamer := NewContainerDumpStreamer(NewDockerStreamer(docker.RawClient()))
	write := func(t *testing.T, database string, maxBytes int64) *heldFixture {
		f := newHeldFixture(t, true)
		f.writer.SetDumpStreamer(domain.ModeDocker, streamer)
		f.writer.SetMaxBytes(maxBytes)
		inst := heldMySQLInstance(domain.ModeDocker)
		inst.Namespace, inst.DatabaseName = result.Namespace, database
		if err := f.writer.Write(ctx, inst); err != nil {
			t.Fatal(err)
		}
		return f
	}

	t.Run("a whole dump restores", func(t *testing.T) {
		f := write(t, "shop", DefaultHeldBackupMaxBytes)
		if record := f.records.only(t); record.status != "COMPLETED" || record.size != int64(len(f.uploader.body)) {
			t.Fatalf("a whole dump completes: %+v", record)
		}
		rootSQL(t, "", "CREATE DATABASE restored")
		rootSQL(t, "restored", gunzipHeld(t, f.uploader.body))
		got := rootSQL(t, "restored", `SELECT COUNT(*) FROM kept;
SELECT COUNT(*) FROM information_schema.triggers WHERE trigger_schema = 'restored';
SELECT COUNT(*) FROM information_schema.routines WHERE routine_schema = 'restored';
SELECT COUNT(*) FROM information_schema.events WHERE event_schema = 'restored';`)
		if strings.Fields(got)[0] != "2000" || strings.Join(strings.Fields(got)[1:], ",") != "1,1,1" {
			t.Fatalf("rows, trigger, routine and event come back: %q", got)
		}
	})
	t.Run("a missing database stores nothing", func(t *testing.T) {
		write(t, "no_such_database", DefaultHeldBackupMaxBytes).failedWithNoObject(t, "mysqldump")
	})
	t.Run("a server that is not writable stores nothing", func(t *testing.T) {
		rootSQL(t, "", "SET GLOBAL super_read_only=ON")
		defer rootSQL(t, "", "SET GLOBAL super_read_only=OFF")
		write(t, "shop", DefaultHeldBackupMaxBytes).failedWithNoObject(t, "mysqldump")
	})
	t.Run("a dump over the cap stores nothing", func(t *testing.T) {
		write(t, "shop", 4096).failedWithNoObject(t, "size cap")
	})
}

func gunzipHeld(t *testing.T, object []byte) string {
	t.Helper()
	reader, err := gzip.NewReader(bytes.NewReader(object))
	if err != nil {
		t.Fatalf("the object is one gzip stream: %v", err)
	}
	sql, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("the object is one gzip stream: %v", err)
	}
	return string(sql)
}
