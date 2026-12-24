//go:build integration

package service

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1260 on a real MOCO cluster: a 5GiB plan's volume (5 + 3GiB) takes a full import while the
// logs are uploaded and removed every minute, and a restore into a moment in the middle of it,
// after the server lost those logs, is exact. The volume must be a real 8GiB filesystem to prove
// the fit (bind a PersistentVolume to the claim before the run).
//
//	MOCO_IT_IMPORT=it1260 (the project's name) plus the MOCO_IT_* of TestMOCOShippedBinlogs
func TestMOCOFullImportFitsItsRoomAndRestoresAfterThePurge(t *testing.T) {
	kubeconfig, project := os.Getenv("MOCO_IT_KUBECONFIG"), os.Getenv("MOCO_IT_IMPORT")
	if kubeconfig == "" || project == "" {
		t.Skip("MOCO_IT_KUBECONFIG and MOCO_IT_IMPORT are not set")
	}
	const batches, rows = 250, 20_000
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Minute)
	defer cancel()
	raw, err := k8s.NewClientWith(k8s.ClientOptions{KubeconfigPath: kubeconfig})
	if err != nil {
		t.Fatal(err)
	}
	client := raw.WithProjectAccess(k8s.ProjectAccess{ClusterRole: "cluster-admin", ServiceAccount: "default", Namespace: "default"})
	lab := newMOCOLabNamed(t, client, project, config.TierConfig{Instances: 1, StorageSize: "5Gi", CPU: "1", Memory: "1Gi"})
	lab.count = "SELECT COUNT(*) FROM app.blobs"

	lab.sql(ctx, t, lab.namespace, lab.project, "CREATE TABLE app.blobs (id BIGINT AUTO_INCREMENT PRIMARY KEY, body VARCHAR(1000))")
	lab.sql(ctx, t, lab.namespace, lab.project, "CREATE TABLE app.seed (body VARCHAR(1000))",
		"SET SESSION cte_max_recursion_depth = "+strconv.Itoa(rows),
		fmt.Sprintf("INSERT INTO app.seed (body) WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < %d) SELECT HEX(RANDOM_BYTES(500)) FROM n", rows))
	lab.backup(ctx, t)
	primary := k8s.MySQLPodName(lab.inst.Infra, 0)
	shell := func(command string) string {
		out, err := client.ExecInPod(ctx, lab.namespace, primary, provisioner.MOCOMySQLContainer, []string{"sh", "-c", command})
		if err != nil {
			t.Logf("%s: %v", command, err)
		}
		return strings.TrimSpace(out)
	}
	start := time.Now()
	stop, done := make(chan struct{}), make(chan struct{})
	lowest, peakLogs := int64(1<<62), int64(0)
	measure := func() {
		fields := strings.Fields(shell("df -P -k /var/lib/mysql | tail -1; du -ck /var/lib/mysql/data/binlog.* | tail -1"))
		if len(fields) >= 8 {
			free, _ := strconv.ParseInt(fields[3], 10, 64)
			logs, _ := strconv.ParseInt(fields[6], 10, 64)
			lowest, peakLogs = min(lowest, free), max(peakLogs, logs)
			t.Logf("%4.0fs free %d MiB, binary logs %d MiB", time.Since(start).Seconds(), free/1024, logs/1024)
		}
	}
	go func() {
		defer close(done)
		sample, ship := time.NewTicker(5*time.Second), time.NewTicker(time.Minute)
		defer sample.Stop()
		defer ship.Stop()
		for {
			select {
			case <-stop:
				return
			case <-sample.C:
				measure()
			case <-ship.C:
				tendBinlogs(ctx, t, lab)
			}
		}
	}()
	moment := importBlobs(ctx, t, lab, batches)
	imported := time.Since(start)
	close(stop)
	<-done
	for range 2 {
		tendBinlogs(ctx, t, lab)
	}
	t.Logf("imported %d rows in %s; lowest free %d MiB, binary logs peaked at %d MiB", batches*rows, imported.Round(time.Second), lowest/1024, peakLogs/1024)
	t.Logf("volume: %s", shell("df -h /var/lib/mysql | tail -1"))
	mysqlData := shell(mysqlDataSize)
	t.Logf("the customer's data (KiB, free inside): %q", mysqlData)
	files := lab.sql(ctx, t, lab.namespace, lab.project, "SHOW BINARY LOGS")
	t.Logf("binary logs left:\n%s", files)
	requirePurged(t, files)
	lab.restoreAndCount(ctx, t, "r", moment, batches/2*rows)
}

// tendBinlogs is one pass of the sweep over the lab's database.
func tendBinlogs(ctx context.Context, t *testing.T, lab *mocoLab) {
	if err := lab.adapter.ShipBinlogs(ctx, lab.inst); err != nil {
		t.Logf("ship: %v", err)
	}
	if err := lab.adapter.PurgeBinlogs(ctx, lab.inst); err != nil {
		t.Logf("purge: %v", err)
	}
}

func requirePurged(t *testing.T, files string) {
	t.Helper()
	if strings.Contains(files, "binlog.000001\t") {
		t.Fatal("nothing was removed from the server")
	}
}

// importBlobs writes the import batch by batch and returns a second in its middle.
func importBlobs(ctx context.Context, t *testing.T, lab *mocoLab, batches int) (moment time.Time) {
	for batch := 1; batch <= batches; batch++ {
		lab.sql(ctx, t, lab.namespace, lab.project, "INSERT INTO app.blobs (body) SELECT body FROM app.seed")
		if batch == batches/2 {
			time.Sleep(1100 * time.Millisecond)
			moment = time.Now().UTC().Truncate(time.Second)
			time.Sleep(1100 * time.Millisecond)
		}
	}
	return moment
}
