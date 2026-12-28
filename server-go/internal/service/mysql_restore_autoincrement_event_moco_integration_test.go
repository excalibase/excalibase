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

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// An event that inserts into a generated key every second, and one the customer has switched off.
const numberedTickSQL = "DELIMITER $$\nCREATE EVENT app.tick ON SCHEDULE EVERY 1 SECOND DO BEGIN " +
	"INSERT INTO app.ticks (at, server) VALUES (NOW(6), @@server_uuid); COMMIT; END$$\n" +
	"CREATE EVENT app.paused ON SCHEDULE EVERY 1 SECOND DISABLE DO BEGIN DELETE FROM app.notes; END$$\nDELIMITER ;\nSELECT 1"

// numberedTicks counts and sums the rows written before point, ids and times, so that a row taken by another
// server's event shows. Every one of them is the source's, whichever of its servers was the primary then; a row
// of a restored server is from after point.
func numberedTicks(point time.Time) string {
	return "SELECT COUNT(*), COALESCE(BIT_XOR(CRC32(CONCAT(id, ' ', at, ' ', server))), 0) FROM app.ticks WHERE UNIX_TIMESTAMP(at) < " +
		strconv.FormatInt(point.Unix(), 10)
}

type eventRestore struct {
	lab    *mocoLab
	source string
	point  time.Time
	want   string
}

// check reads the restored database: exactly the source's rows, none of its own event from the first moment of
// the load to the end of the replay, and afterwards events as they were.
func (e eventRestore) check(ctx context.Context, t *testing.T, project string, copies int) {
	t.Helper()
	namespace := "org1-" + project
	query := numberedTicks(e.point)
	requireEveryCopyHolds(ctx, t, e.lab, project, query, e.want, copies)
	_, last := replayedSpan(ctx, t, e.lab, project, e.source)
	time.Sleep(4 * time.Second)
	own := fmt.Sprintf("SELECT COUNT(*) FROM app.ticks WHERE UNIX_TIMESTAMP(at) >= %d AND UNIX_TIMESTAMP(at) ", e.point.Unix())
	during := e.lab.sql(ctx, t, namespace, project, own+fmt.Sprintf("<= %f", last))
	after := e.lab.sql(ctx, t, namespace, project, own+fmt.Sprintf("> %f", last))
	if during != "0" {
		t.Errorf("the restored server's event added %s rows before the replay ended", during)
	}
	if after == "0" {
		t.Error("the event does not run after the restore")
	}
	if status := e.lab.sql(ctx, t, namespace, project, "SELECT STATUS FROM information_schema.EVENTS WHERE EVENT_NAME = 'paused'"); status != "DISABLED" {
		t.Errorf("the event the customer switched off is %q", status)
	}
	for index := range copies {
		out := e.lab.sqlOn(ctx, t, namespace, k8s.MySQLPodName(domain.NewInfraNames(project), int64(index)), "SELECT @@GLOBAL.event_scheduler")
		if out != "ON" {
			t.Errorf("copy %d runs events: %q", index, out)
		}
	}
	t.Logf("own event rows before the replay ended %s, after %s", during, after)
}

// growCopies gives the source more copies and checks that each holds the events as the first does.
func growCopies(ctx context.Context, t *testing.T, lab *mocoLab, copies int) {
	t.Helper()
	name := k8s.MySQLClusterName(lab.inst.Infra)
	// Quiet while the copies are cloned: writes beside the first clone can keep it from ever ending.
	lab.sql(ctx, t, lab.namespace, lab.project, "SET GLOBAL event_scheduler = OFF")
	err := rewriteCluster(ctx, lab.client, k8s.MOCOClusterGVR, lab.namespace, name, func(c *unstructured.Unstructured) (*unstructured.Unstructured, bool) {
		grown, err := k8s.WithMySQLCopies(c, copies)
		if err != nil {
			t.Fatal(err)
		}
		return grown, true
	})
	if err != nil {
		t.Fatalf("give the source %d copies: %v", copies, err)
	}
	lab.plan.Instances = copies
	time.Sleep(20 * time.Second)
	if err := lab.mysql.AwaitRestored(ctx, lab.adapter.poller, lab.namespace, lab.project, copies); err != nil {
		t.Fatalf("the source with %d copies: %v", copies, err)
	}
	lab.requireHealthy(ctx, t)
	lab.sql(ctx, t, lab.namespace, lab.project, "SET GLOBAL event_scheduler = ON")
	for index := range copies {
		pod := k8s.MySQLPodName(lab.inst.Infra, int64(index))
		got := lab.sqlOn(ctx, t, lab.namespace, pod, "SELECT GROUP_CONCAT(EVENT_NAME, ' ', STATUS ORDER BY EVENT_NAME) FROM information_schema.EVENTS")
		if got != "paused DISABLED,tick ENABLED" {
			t.Fatalf("source copy %d holds the events as %q", index, got)
		}
	}
}

// EXC-1370 on a real MOCO cluster, with MOCO_IT_INSTANCES copies (1): the source has an event that inserts into
// an auto-increment table every second. Restored to a time after the last backup, into a new project and then in
// place, each gives exactly the source's rows.
//
//	MOCO_IT_EVENTS=1 with the variables of TestMOCOShippedBinlogsReachPastTheLastBackup.
func TestMOCORestoresBesideAnAutoIncrementEvent(t *testing.T) {
	kubeconfig := os.Getenv("MOCO_IT_KUBECONFIG")
	if kubeconfig == "" || os.Getenv("MOCO_IT_EVENTS") == "" {
		t.Skip("MOCO_IT_KUBECONFIG and MOCO_IT_EVENTS are not set")
	}
	copies, _ := strconv.Atoi(os.Getenv("MOCO_IT_INSTANCES"))
	copies = max(copies, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Minute)
	defer cancel()
	raw, err := k8s.NewClientWith(k8s.ClientOptions{KubeconfigPath: kubeconfig})
	if err != nil {
		t.Fatal(err)
	}
	client := raw.WithProjectAccess(k8s.ProjectAccess{ClusterRole: "cluster-admin", ServiceAccount: "default", Namespace: "default"})
	lab := newMOCOLab(t, client, 1)
	bulk := "INSERT INTO app.bulk (body) SELECT REPEAT(HEX(RANDOM_BYTES(20)), 20) FROM " +
		"(WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 1000) SELECT i FROM n) rows_"
	lab.sql(ctx, t, lab.namespace, lab.project, "CREATE TABLE app.notes (id INT AUTO_INCREMENT PRIMARY KEY, body TEXT)", insertMOCONotes(100),
		"CREATE TABLE app.bulk (id INT AUTO_INCREMENT PRIMARY KEY, body VARCHAR(1000))",
		"CREATE TABLE app.ticks (id INT AUTO_INCREMENT PRIMARY KEY, at TIMESTAMP(6) NOT NULL, server CHAR(36) NOT NULL)",
		"CREATE USER 'cust'@'%' IDENTIFIED BY '"+shutCurrent+"'", numberedTickSQL)
	// More copies are given after the events exist, so each copy is a clone and keeps them as they are. An event
	// made while a replica exists is disabled there, and MOCO's dump of a replica brings it back disabled.
	if copies > 1 {
		growCopies(ctx, t, lab, copies)
	}
	// Enough in the dump that its load lasts many of the event's turns.
	for range 100 {
		lab.sql(ctx, t, lab.namespace, lab.project, bulk)
	}
	lab.requireHealthy(ctx, t)
	lab.backup(ctx, t)
	for range 40 {
		lab.sql(ctx, t, lab.namespace, lab.project, bulk, "UPDATE app.bulk SET body = REVERSE(body) ORDER BY id DESC LIMIT 5000")
	}
	lab.sql(ctx, t, lab.namespace, lab.project, insertMOCONotes(50))
	time.Sleep(3 * time.Second)
	point := time.Now().UTC().Truncate(time.Second)
	time.Sleep(3 * time.Second)
	lab.sql(ctx, t, lab.namespace, lab.project, insertMOCONotes(25))
	if err := lab.adapter.ShipBinlogs(ctx, lab.inst); err != nil {
		t.Fatalf("ShipBinlogs: %v", err)
	}
	source := lab.sql(ctx, t, lab.namespace, lab.project, "SELECT @@server_uuid")
	want := lab.sql(ctx, t, lab.namespace, lab.project, numberedTicks(point))
	if strings.HasPrefix(want, "0\t") {
		t.Fatal("the source's event wrote nothing")
	}
	run := eventRestore{lab: lab, source: source, point: point, want: want}

	t.Run("new project", func(t *testing.T) {
		lab.restoreCopies = copies
		start := time.Now()
		project := lab.restoreAndCount(ctx, t, "n", point, 150)
		t.Logf("RESTORE new project, %d copies: %s", copies, time.Since(start).Round(time.Second))
		run.check(ctx, t, project, copies)
	})
	t.Run("in place", func(t *testing.T) { run.inPlace(ctx, t, copies) })
}

func (e eventRestore) inPlace(ctx context.Context, t *testing.T, copies int) {
	lab := e.lab
	instances, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	lab.inst.StorageSize = lab.plan.StorageSize
	if err := instances.Create(lab.inst); err != nil {
		t.Fatal(err)
	}
	projects := &shutProjects{lab: lab, instances: instances}
	restorer := NewInPlaceRestore(InPlaceRestoreConfig{Projects: projects, Instances: instances, Probe: projects})
	start := time.Now()
	err = restorer.Restore(ctx, lab.adapter, lab.project, domain.RestoreRequest{TargetTime: &domain.ZonedTime{Time: e.point}})
	t.Logf("RESTORE in place, %d copies: %s", copies, time.Since(start).Round(time.Second))
	if err != nil {
		t.Fatalf("restore in place: %v", err)
	}
	if got := lab.sql(ctx, t, lab.namespace, lab.project, "SELECT COUNT(*) FROM app.notes"); got != "150" {
		t.Errorf("notes %s, want 150", got)
	}
	e.check(ctx, t, lab.project, copies)
}
