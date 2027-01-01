//go:build integration

package service

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// TestMOCOPurgeWaitsForASlowBackup stops a backup's dump after MOCO noted the file it starts from,
// writes and tends past several files, then lets it finish: a restore after it must work (EXC-1260).
//
//	MOCO_IT_SLOW_DUMP=<project> with the variables of TestMOCOShippedBinlogsReachPastTheLastBackup.
func TestMOCOPurgeWaitsForASlowBackup(t *testing.T) {
	kubeconfig, project := os.Getenv("MOCO_IT_KUBECONFIG"), os.Getenv("MOCO_IT_SLOW_DUMP")
	if kubeconfig == "" || project == "" {
		t.Skip("MOCO_IT_KUBECONFIG and MOCO_IT_SLOW_DUMP are not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
	defer cancel()
	raw, err := k8s.NewClientWith(k8s.ClientOptions{KubeconfigPath: kubeconfig})
	if err != nil {
		t.Fatal(err)
	}
	client := raw.WithProjectAccess(k8s.ProjectAccess{ClusterRole: "cluster-admin", ServiceAccount: "default", Namespace: "default"})
	lab := newMOCOLabNamed(t, client, project, config.TierConfig{Instances: 1, StorageSize: "5Gi", CPU: "1", Memory: "1Gi"})
	write := func() {
		lab.sql(ctx, t, lab.namespace, lab.project, insertMOCONotes(50), "FLUSH BINARY LOGS")
		time.Sleep(1100 * time.Millisecond)
	}
	lab.sql(ctx, t, lab.namespace, lab.project, "CREATE TABLE app.notes (id INT AUTO_INCREMENT PRIMARY KEY, body TEXT)", insertMOCONotes(100),
		"CREATE TABLE app.bulk (body VARCHAR(1000))", "SET SESSION cte_max_recursion_depth = 200000",
		"INSERT INTO app.bulk WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 200000) SELECT HEX(RANDOM_BYTES(500)) FROM n")
	lab.backup(ctx, t)
	write()
	tendBinlogs(ctx, t, lab)

	ref, err := lab.adapter.TriggerManual(ctx, lab.inst)
	if err != nil {
		t.Fatalf("TriggerManual: %v", err)
	}
	signal := stopDump(ctx, t, lab, ref.ID)
	atStart := binlogNames(lab.sql(ctx, t, lab.namespace, lab.project, "SHOW BINARY LOGS"))
	current := atStart[len(atStart)-1]
	for range 5 {
		write()
		tendBinlogs(ctx, t, lab)
	}
	during := binlogNames(lab.sql(ctx, t, lab.namespace, lab.project, "SHOW BINARY LOGS"))
	t.Logf("newest file at the stop %s; files after five tends %v", current, during)
	for _, file := range atStart {
		if !strings.Contains(" "+strings.Join(during, " ")+" ", " "+file+" ") {
			t.Fatalf("%s was removed while the backup ran", file)
		}
	}
	signal("CONT")
	if err := lab.adapter.poller.WaitUntilReady(ctx, "slow backup", func(ctx context.Context) (bool, error) {
		status, err := lab.adapter.BackupStatusOf(ctx, lab.inst, ref.ID)
		return err == nil && status == backupStatusCompleted, nil
	}); err != nil {
		t.Fatal(err)
	}
	lab.sql(ctx, t, lab.namespace, lab.project, insertMOCONotes(70))
	// A time is restored only once it is well after the backup.
	time.Sleep(storeClockSlack + 2*time.Second)
	moment := time.Now().UTC().Truncate(time.Second)
	time.Sleep(1100 * time.Millisecond)
	write()
	if err := lab.adapter.ShipBinlogs(ctx, lab.inst); err != nil {
		t.Fatalf("ship after the slow backup: %v", err)
	}
	lab.restoreAndCount(ctx, t, "r", moment, 100+50+5*50+70)
	if err := lab.adapter.PurgeBinlogs(ctx, lab.inst); err != nil {
		t.Fatalf("purge after the backup: %v", err)
	}
	after := binlogNames(lab.sql(ctx, t, lab.namespace, lab.project, "SHOW BINARY LOGS"))
	t.Logf("files once the backup ended: %v", after)
	if len(after) >= len(during) {
		t.Fatalf("nothing was removed once the backup ended: %v", after)
	}
}

func binlogNames(listed string) (names []string) {
	for _, line := range strings.Split(listed, "\n") {
		if name, _, found := strings.Cut(line, "\t"); found {
			names = append(names, name)
		}
	}
	return names
}

// stopDump freezes the backup pod's mysqlsh a moment after it starts, and fails if that left writes
// held back. The answer sends the frozen processes a signal.
func stopDump(ctx context.Context, t *testing.T, lab *mocoLab, job string) (signal func(string)) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Minute)
	for time.Now().Before(deadline) {
		pods, err := lab.client.GetPods(ctx, lab.namespace, "job-name="+job)
		if err != nil || len(pods) == 0 || pods[0].Status.Phase != corev1.PodRunning {
			time.Sleep(time.Second)
			continue
		}
		pod, container := pods[0].Name, pods[0].Spec.Containers[0].Name
		signal = func(name string) {
			script := "n=0; for p in /proc/[0-9]*; do case $(cat $p/comm 2>/dev/null) in mysqlsh*) kill -" + name + " ${p##*/} && n=$((n+1));; esac; done; echo $n"
			out, err := lab.client.ExecInPod(ctx, lab.namespace, pod, container, []string{"sh", "-c", script})
			t.Logf("kill -%s: %s %v", name, strings.TrimSpace(out), err)
		}
		script := "for i in $(seq 1 600); do for p in /proc/[0-9]*; do case $(cat $p/comm 2>/dev/null) in mysqlsh*) sleep 1; kill -STOP ${p##*/} && echo stopped && exit 0;; esac; done; sleep 0.2; done"
		out, err := lab.client.ExecInPod(ctx, lab.namespace, pod, container, []string{"sh", "-c", script})
		if err != nil || !strings.Contains(out, "stopped") {
			t.Fatalf("the dump was not caught: %q %v", out, err)
		}
		lab.sql(ctx, t, lab.namespace, lab.project, "SET SESSION lock_wait_timeout = 5", "INSERT INTO app.bulk VALUES ('probe')")
		return signal
	}
	t.Fatal("the backup pod did not run")
	return nil
}
