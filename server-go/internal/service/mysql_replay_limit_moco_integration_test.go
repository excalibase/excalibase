//go:build integration

package service

import (
	"context"
	"errors"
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

// TestMOCOReplayLimit is EXC-1289 on a real MOCO cluster with 1 GiB: a change
// just under the limit restores, through MOCO's own replay and through the
// shipped binlogs; one just over it is refused.
//
// The variables are those of TestMOCOShippedBinlogsReachPastTheLastBackup.
func TestMOCOReplayLimit(t *testing.T) {
	kubeconfig := os.Getenv("MOCO_IT_KUBECONFIG")
	if kubeconfig == "" {
		t.Skip("MOCO_IT_KUBECONFIG is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Minute)
	defer cancel()
	raw, err := k8s.NewClientWith(k8s.ClientOptions{KubeconfigPath: kubeconfig})
	if err != nil {
		t.Fatal(err)
	}
	client := raw.WithProjectAccess(k8s.ProjectAccess{ClusterRole: "cluster-admin", ServiceAccount: "default", Namespace: "default"})
	lab := newMOCOLabNamed(t, client, fmt.Sprintf("rlim%d", time.Now().UnixNano()%100_000),
		config.TierConfig{Instances: 1, StorageSize: "2Gi", CPU: "1", Memory: "1Gi"})
	lab.count, lab.mocoAlone = "SELECT SUM(v) FROM app.big", true
	lab.sql(ctx, t, lab.namespace, lab.project, "CREATE TABLE app.big (id INT AUTO_INCREMENT PRIMARY KEY, v INT NOT NULL DEFAULT 0, body VARCHAR(1000))",
		"INSERT INTO app.big (body) VALUES (REPEAT('a', 1000))")
	for range 14 {
		lab.sql(ctx, t, lab.namespace, lab.project, "INSERT INTO app.big (body) SELECT body FROM app.big")
	}
	lab.backup(ctx, t)
	// A time is offered only once it is surely after the backup.
	time.Sleep(storeClockSlack + time.Second)
	// An update writes each row twice, about 2 KiB of binlog: 4000 rows are about 8 MiB, under the 24 MiB limit at 1 GiB; 13000 are over it.
	update := func(rows int, letter string) time.Time {
		time.Sleep(1100 * time.Millisecond)
		lab.sql(ctx, t, lab.namespace, lab.project,
			fmt.Sprintf("UPDATE app.big SET v = v + 1, body = REPEAT('%s', 1000) ORDER BY id LIMIT %d", letter, rows))
		time.Sleep(1100 * time.Millisecond)
		moment := time.Now().UTC().Truncate(time.Second)
		time.Sleep(1100 * time.Millisecond)
		return moment
	}
	under := update(4000, "b")
	over := update(13000, "c")
	// The second backup has MOCO save the first one's binlogs: its own replay reads them.
	lab.backup(ctx, t)

	fits := func(point time.Time) error {
		backups, marks, err := lab.adapter.catalog(ctx, lab.inst)
		if err != nil {
			t.Fatal(err)
		}
		return lab.adapter.requireReplayFits(ctx, lab.inst, backups, marks, point, func() (string, error) { return "1Gi", nil })
	}
	if err := fits(over); !errors.Is(err, ErrRestoreTargetInvalid) || !strings.Contains(err.Error(), "just before that change") {
		t.Fatalf("a change over the limit, in MOCO's binlogs: %v", err)
	} else {
		t.Log(err)
	}
	if err := fits(under); err != nil {
		t.Fatalf("a change under the limit, in MOCO's binlogs: %v", err)
	}
	lab.restoreAndCount(ctx, t, "m", under, 4000)
	logPeakMemory(ctx, t, lab, lab.project+"m")

	third := update(4000, "d")
	if err := lab.adapter.ShipBinlogs(ctx, lab.inst); err != nil {
		t.Fatalf("ship: %v", err)
	}
	if err := fits(third); err != nil {
		t.Fatalf("a change under the limit, in shipped binlogs: %v", err)
	}
	lab.mocoAlone = false
	lab.restoreAndCount(ctx, t, "s", third, 4000+13000+4000)
	logPeakMemory(ctx, t, lab, lab.project+"s")

	// A probe of the room above the limit, not part of the proof.
	if rows, _ := strconv.Atoi(os.Getenv("MOCO_IT_REPLAY_PROBE")); rows > 0 {
		probe := update(rows, "e")
		if err := lab.adapter.ShipBinlogs(ctx, lab.inst); err != nil {
			t.Fatalf("ship: %v", err)
		}
		lab.restoreAndCount(ctx, t, "p", probe, 4000+13000+4000+rows)
		logPeakMemory(ctx, t, lab, lab.project+"p")
	}
}

// logPeakMemory reports the most memory the restored mysqld's container held.
func logPeakMemory(ctx context.Context, t *testing.T, lab *mocoLab, project string) {
	t.Helper()
	pod := k8s.MySQLPodName(domain.NewInfraNames(project), 0)
	out, err := lab.client.ExecInPod(ctx, "org1-"+project, pod, provisioner.MOCOMySQLContainer, []string{"sh", "-c",
		"cat /sys/fs/cgroup/memory.peak; grep '^anon ' /sys/fs/cgroup/memory.stat; grep oom_kill /sys/fs/cgroup/memory.events"})
	t.Logf("%s: peak, anon now, kills: %s %v", project, strings.Join(strings.Fields(out), " "), err)
}
