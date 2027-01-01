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
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// The event writes a row a second, saying which server wrote it. A row of the restored server is one its
// own event added; the source's rows are the data.
const eventTicksSQL = "DELIMITER $$\nCREATE EVENT app.tick ON SCHEDULE EVERY 1 SECOND DO BEGIN " +
	"INSERT INTO app.ticks VALUES (UUID(), NOW(6), @@server_uuid); COMMIT; END$$\nDELIMITER ;\nSELECT 1"

// EXC-1260 on a real MOCO cluster: a new project restored to a time after the last backup, from a database with
// an event that writes every second. From the end of the dump's load to the end of the replay the event adds
// nothing, every row up to the point is there, and afterwards the event runs again on every copy's data.
//
//	MOCO_IT_EVENTS=1 with the variables of TestMOCOShippedBinlogsReachPastTheLastBackup.
func TestMOCONewProjectRestoreAddsNoEventRowsDuringItsReplay(t *testing.T) {
	kubeconfig := os.Getenv("MOCO_IT_KUBECONFIG")
	if kubeconfig == "" || os.Getenv("MOCO_IT_EVENTS") == "" {
		t.Skip("MOCO_IT_KUBECONFIG and MOCO_IT_EVENTS are not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Minute)
	defer cancel()
	raw, err := k8s.NewClientWith(k8s.ClientOptions{KubeconfigPath: kubeconfig})
	if err != nil {
		t.Fatal(err)
	}
	client := raw.WithProjectAccess(k8s.ProjectAccess{ClusterRole: "cluster-admin", ServiceAccount: "default", Namespace: "default"})
	lab := newMOCOLab(t, client, 1)
	lab.sql(ctx, t, lab.namespace, lab.project, "CREATE TABLE app.notes (id INT AUTO_INCREMENT PRIMARY KEY, body TEXT)", insertMOCONotes(100),
		"CREATE TABLE app.bulk (id INT AUTO_INCREMENT PRIMARY KEY, body VARCHAR(1000))",
		"CREATE TABLE app.ticks (id CHAR(36) PRIMARY KEY, at TIMESTAMP(6) NOT NULL, server CHAR(36) NOT NULL)", eventTicksSQL)
	lab.backup(ctx, t)
	// Enough after the backup that the replay lasts many of the event's turns.
	for range 80 {
		lab.sql(ctx, t, lab.namespace, lab.project, "INSERT INTO app.bulk (body) SELECT REPEAT(HEX(RANDOM_BYTES(20)), 20) FROM "+
			"(WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 1000) SELECT i FROM n) rows_",
			"UPDATE app.bulk SET body = REVERSE(body) ORDER BY id DESC LIMIT 5000")
	}
	lab.sql(ctx, t, lab.namespace, lab.project, insertMOCONotes(50))
	// A time is restored only once it is well after the backup.
	time.Sleep(storeClockSlack + 2*time.Second)
	point := time.Now().UTC().Truncate(time.Second)
	time.Sleep(3 * time.Second)
	lab.sql(ctx, t, lab.namespace, lab.project, insertMOCONotes(25))
	if err := lab.adapter.ShipBinlogs(ctx, lab.inst); err != nil {
		t.Fatalf("ShipBinlogs: %v", err)
	}
	source := lab.sql(ctx, t, lab.namespace, lab.project, "SELECT @@server_uuid")
	expected := lab.sql(ctx, t, lab.namespace, lab.project, ticksOf(source, "UNIX_TIMESTAMP(at) < "+strconv.FormatInt(point.Unix(), 10)))
	if strings.HasPrefix(expected, "0\t") {
		t.Fatal("the source's event wrote nothing")
	}
	for _, copies := range []int{1, 3} {
		t.Run(fmt.Sprintf("copies=%d", copies), func(t *testing.T) {
			lab.restoreCopies = copies
			project := lab.restoreAndCount(ctx, t, "c"+strconv.Itoa(copies), point, 150)
			requireNoEventRows(ctx, t, lab, project, source, expected, copies)
		})
	}
}

// ticksOf counts and sums the ids of the rows server wrote where where holds.
func ticksOf(server, where string) string {
	return "SELECT COUNT(*), COALESCE(BIT_XOR(CRC32(id)), 0) FROM app.ticks WHERE server = '" + server + "' AND " + where
}

func requireNoEventRows(ctx context.Context, t *testing.T, lab *mocoLab, project, source, expected string, copies int) {
	t.Helper()
	namespace := "org1-" + project
	if got := lab.sql(ctx, t, namespace, project, ticksOf(source, "TRUE")); got != expected {
		t.Errorf("the source's event rows: %q, want %q", got, expected)
	}
	names := domain.NewInfraNames(project)
	cluster, err := lab.client.GetCRD(ctx, k8s.MOCOClusterGVR, namespace, k8s.MySQLClusterName(names))
	if err != nil {
		t.Fatal(err)
	}
	raw, _, _ := unstructured.NestedString(cluster.Object, "status", "restoredTime")
	loaded, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		t.Fatalf("when the dump was loaded: %q", raw)
	}
	first, last := replayedSpan(ctx, t, lab, project, source)
	if last-first < 3 {
		t.Fatalf("the replay lasted %.1fs, too short to show anything", last-first)
	}
	own := func(where string) int {
		out := lab.sql(ctx, t, namespace, project, "SELECT COUNT(*) FROM app.ticks WHERE server <> '"+source+"' AND "+where)
		count, err := strconv.Atoi(out)
		if err != nil {
			t.Fatalf("count: %q", out)
		}
		return count
	}
	// The load's own second is left out: the time it is noted at has no fraction.
	from := loaded.Unix() + 1
	during := own(fmt.Sprintf("UNIX_TIMESTAMP(at) > %d AND UNIX_TIMESTAMP(at) <= %f", from, last))
	time.Sleep(4 * time.Second)
	after := own(fmt.Sprintf("UNIX_TIMESTAMP(at) > %f", last))
	t.Logf("event rows of the restored server: while the dump loaded %d, after the load until the replay ended %d, after %d; replay %.0fs",
		own(fmt.Sprintf("UNIX_TIMESTAMP(at) <= %d", from)), during, after, last-first)
	if during != 0 {
		t.Errorf("the event added %d rows during the replay", during)
	}
	if after == 0 {
		t.Error("the event does not run after the restore")
	}
	requireEveryCopyHolds(ctx, t, lab, project, ticksOf(source, "TRUE"), expected, copies)
}

// replayedSpan is when the restored primary applied the first and the last of the source's transactions.
func replayedSpan(ctx context.Context, t *testing.T, lab *mocoLab, project, source string) (first, last float64) {
	t.Helper()
	script := `mysqlbinlog /var/lib/mysql/data/binlog.[0-9]* | awk -v src="` + source + `" '
/immediate_commit_timestamp=/ { s=$0; sub(/.*immediate_commit_timestamp=/, "", s); sub(/[^0-9].*/, "", s); at=s }
/GTID_NEXT=/ && index($0, src) { if (!min) min=at; max=at }
END { printf "%.6f %.6f\n", min/1000000, max/1000000 }'`
	out, err := lab.client.ExecInPod(ctx, "org1-"+project, k8s.MySQLPodName(domain.NewInfraNames(project), 0), provisioner.MOCOMySQLContainer, []string{"sh", "-c", script})
	if err != nil {
		t.Fatalf("read the restored server's binary logs: %v", err)
	}
	if _, err := fmt.Sscan(out, &first, &last); err != nil || first == 0 {
		t.Fatalf("no replayed transaction in the binary logs: %q", out)
	}
	return first, last
}

func requireEveryCopyHolds(ctx context.Context, t *testing.T, lab *mocoLab, project, query, want string, copies int) {
	t.Helper()
	for index := range copies {
		pod := k8s.MySQLPodName(domain.NewInfraNames(project), int64(index))
		out, err := lab.client.ExecInPodStdin(ctx, "org1-"+project, pod, provisioner.MOCOMySQLContainer,
			[]string{"mysql", "--defaults-extra-file=" + provisioner.MOCOAdminDefaultsFile, "--batch", "--skip-column-names"}, query+";\n")
		if got := strings.TrimSpace(out); err != nil || got != want {
			t.Errorf("copy %d holds %q (%v), want %q", index, got, err, want)
		}
	}
}
