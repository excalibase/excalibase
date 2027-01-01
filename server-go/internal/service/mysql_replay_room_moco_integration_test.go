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
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// TestMOCOReplayOfATailBiggerThanTheFreeRoomFits restores to a point whose replay writes more binlog
// than the restored database's filesystem has free (EXC-1260). The restored claim
// (mysql-data-moco-<MOCO_IT_REPLAY_ROOM>r-mysql-0 in org1-<name>r) must be bound to such a
// filesystem beforehand: local-path does not hold a claim to its size.
//
//	MOCO_IT_REPLAY_ROOM=<project> with the variables of TestMOCOShippedBinlogsReachPastTheLastBackup.
func TestMOCOReplayOfATailBiggerThanTheFreeRoomFits(t *testing.T) {
	kubeconfig, project := os.Getenv("MOCO_IT_KUBECONFIG"), os.Getenv("MOCO_IT_REPLAY_ROOM")
	if kubeconfig == "" || project == "" {
		t.Skip("MOCO_IT_KUBECONFIG and MOCO_IT_REPLAY_ROOM are not set")
	}
	const rows, updates = 100_000, 9
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Minute)
	defer cancel()
	raw, err := k8s.NewClientWith(k8s.ClientOptions{KubeconfigPath: kubeconfig})
	if err != nil {
		t.Fatal(err)
	}
	client := raw.WithProjectAccess(k8s.ProjectAccess{ClusterRole: "cluster-admin", ServiceAccount: "default", Namespace: "default"})
	lab := newMOCOLabNamed(t, client, project, config.TierConfig{Instances: 1, StorageSize: "5Gi", CPU: "1", Memory: "1Gi"})
	lab.count = "SELECT SUM(version) FROM app.big"
	// A disk test: a 1GiB server runs out of memory replaying these (EXC-1289), Standard's does not.
	lab.restoreMemory = "4Gi"
	lab.sql(ctx, t, lab.namespace, lab.project, "CREATE TABLE app.big (id INT AUTO_INCREMENT PRIMARY KEY, version INT NOT NULL DEFAULT 0, body VARCHAR(1000))",
		"SET SESSION cte_max_recursion_depth = "+strconv.Itoa(rows),
		"INSERT INTO app.big (body) WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < "+strconv.Itoa(rows)+") SELECT HEX(RANDOM_BYTES(500)) FROM n")
	lab.backup(ctx, t)
	for range updates {
		// 20MB a transaction: one of 200MB took the small restored server past its memory.
		for from := 0; from < rows; from += rows / 10 {
			lab.sql(ctx, t, lab.namespace, lab.project, fmt.Sprintf("UPDATE app.big SET version = version + 1, body = HEX(RANDOM_BYTES(500)) WHERE id > %d AND id <= %d", from, from+rows/10))
		}
	}
	// A time is restored only once it is well after the backup.
	time.Sleep(storeClockSlack + 2*time.Second)
	moment := time.Now().UTC().Truncate(time.Second)
	time.Sleep(1100 * time.Millisecond)
	if err := lab.adapter.ShipBinlogs(ctx, lab.inst); err != nil {
		t.Fatalf("ship: %v", err)
	}

	stop := watchRestoredDisk(ctx, t, client, project+"r")
	lab.restoreAndCount(ctx, t, "r", moment, rows*updates)
	stop()
	// A change logs the row as it was and as it is: two of its 1000 characters.
	requireBoundedVolume(ctx, t, client, project+"r", updates*rows*2000)
}

// watchRestoredDisk logs the restored database's free room and binlogs until stop, which reports the
// lowest free room, the most binlog held and how much binlog was written in all.
func watchRestoredDisk(ctx context.Context, t *testing.T, client *k8s.Client, project string) (stop func()) {
	done, stopped := make(chan struct{}), make(chan struct{})
	lowest, peak, last := int64(1<<62), int64(0), ""
	namespace, pod := "org1-"+project, k8s.MySQLPodName(domain.NewInfraNames(project), 0)
	go func() {
		defer close(stopped)
		for {
			select {
			case <-done:
				return
			case <-time.After(10 * time.Second):
			}
			out, err := client.ExecInPod(ctx, namespace, pod, provisioner.MOCOMySQLContainer, []string{"sh", "-c",
				"df -P -k /var/lib/mysql | tail -1; du -ck /var/lib/mysql/data/binlog.* | tail -1; ls /var/lib/mysql/data/binlog.[0-9]* | tail -1"})
			fields := strings.Fields(out)
			if err != nil || len(fields) < 9 {
				continue
			}
			free, _ := strconv.ParseInt(fields[3], 10, 64)
			logs, _ := strconv.ParseInt(fields[6], 10, 64)
			lowest, peak, last = min(lowest, free), max(peak, logs), fields[len(fields)-1]
			t.Logf("free %d MiB, binary logs %d MiB, newest %s", free/1024, logs/1024, last[strings.LastIndex(last, "/")+1:])
		}
	}()
	return func() {
		close(done)
		<-stopped
		t.Logf("replay: lowest free %d MiB, binary logs at most %d MiB, newest file %s", lowest/1024, peak/1024, last[strings.LastIndex(last, "/")+1:])
	}
}

// requireBoundedVolume fails a run that shows nothing: a replay writes more than the bytes the rows were
// logged in, so a restored volume larger than that was never short of room.
func requireBoundedVolume(ctx context.Context, t *testing.T, client *k8s.Client, project string, written int64) {
	t.Helper()
	out, err := client.ExecInPod(ctx, "org1-"+project, k8s.MySQLPodName(domain.NewInfraNames(project), 0),
		provisioner.MOCOMySQLContainer, []string{"sh", "-c", "df -P -k /var/lib/mysql | tail -1"})
	fields := strings.Fields(out)
	if err != nil || len(fields) < 4 {
		t.Fatalf("the restored volume: %q %v", out, err)
	}
	total, _ := strconv.ParseInt(fields[1], 10, 64)
	t.Logf("the restored volume holds %d MiB; the replayed changes are at least %d MiB", total/1024, written>>20)
	if total*1024 >= written {
		t.Fatalf("the restored volume (%d MiB) is not smaller than what was replayed: bind a smaller one", total/1024)
	}
}
