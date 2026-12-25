package service

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// guardPods is a MySQL database's disk as the guard reads it, and the statements it runs.
type guardPods struct {
	free, data, dataFree int64
	users                []string
	ran                  []string
	broken               bool
	seen                 int
	// granted says a login holds a writing right on the database again.
	granted bool
}

func (p *guardPods) StreamExecInPod(_ context.Context, _, _, _ string, cmd []string, stdin io.Reader, stdout io.Writer) error {
	return answerWithEndRow(cmd, stdin, stdout, func(statements io.Reader, out io.Writer) error {
		return p.answer(cmd, statements, out)
	})
}

func (p *guardPods) answer(cmd []string, stdin io.Reader, stdout io.Writer) error {
	if p.broken {
		return fmt.Errorf("pod is gone")
	}
	input := ""
	if stdin != nil {
		content, _ := io.ReadAll(stdin)
		input = string(content)
	}
	if strings.HasPrefix(input, "REVOKE") {
		p.granted = false
	}
	switch {
	case stdin == nil && cmd[0] == "sh":
		_, err := fmt.Fprintf(stdout, "Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/x %d %d %d 50%% /var/lib/mysql\n%d\n%d\n",
			8*gib/1024, (8*gib-p.free)/1024, p.free/1024, p.data/1024, p.dataFree)
		return err
	case strings.Contains(input, "FROM mysql.db"):
		_, err := io.WriteString(stdout, map[bool]string{true: "3\n", false: "0\n"}[p.granted])
		return err
	case strings.Contains(input, "FROM mysql.user"):
		_, err := io.WriteString(stdout, strings.Join(p.users, "\n")+"\n")
		return err
	case strings.Contains(input, "processlist"):
		// Both sessions are open until they are ended.
		if p.did("KILL 41") > p.seen {
			p.seen = p.did("KILL 41")
			return nil
		}
		_, err := io.WriteString(stdout, "41\n42\n")
		return err
	}
	p.ran = append(p.ran, input)
	return nil
}

func (p *guardPods) did(part string) (n int) {
	for _, statement := range p.ran {
		n += strings.Count(statement, part)
	}
	return n
}

type mysqlGuardLab struct {
	t       *testing.T
	guard   *MySQLDiskGuard
	pods    *guardPods
	mock    *k8s.MockClient
	notices *recordedReadOnly
	inst    *domain.DatabaseInstance
	clock   time.Time
}

// newMySQLGuardLab is a 5GiB plan made with room: an 8GiB volume.
func newMySQLGuardLab(t *testing.T) *mysqlGuardLab {
	t.Helper()
	ship := newMySQLShipLab(t)
	cluster := ship.mock.CRDs[sourceClusterKey]
	cluster.SetAnnotations(map[string]string{k8s.DiskRoomAnnotation: "3Gi"})
	_ = unstructured.SetNestedSlice(cluster.Object, []interface{}{map[string]interface{}{
		"metadata": map[string]interface{}{"name": "mysql-data"},
		"spec":     map[string]interface{}{"resources": map[string]interface{}{"requests": map[string]interface{}{"storage": "8Gi"}}},
	}}, "spec", "volumeClaimTemplates")
	ship.source.DatabaseName = "app_db"
	store := emptyInstanceStore(t)
	if err := store.Create(ship.source); err != nil {
		t.Fatal(err)
	}
	pods := &guardPods{free: 4 * gib, data: gib, users: []string{"admin", "excalibase_app", "excalibase_runtime"}}
	ship.adapter.SetPodStreamer(pods)
	lab := &mysqlGuardLab{t: t, pods: pods, mock: ship.mock, notices: &recordedReadOnly{}, inst: ship.source,
		clock: time.Date(2026, 12, 25, 3, 0, 0, 0, time.UTC)}
	lab.guard = NewMySQLDiskGuard(NewProvisioningService(store, nil, ship.mock), ship.adapter, lab.notices)
	lab.guard.now = func() time.Time { return lab.clock }
	return lab
}

func (l *mysqlGuardLab) look() {
	l.t.Helper()
	l.clock = l.clock.Add(DiskGuardInterval)
	if err := l.guard.Check(context.Background(), l.inst); err != nil && !l.pods.broken {
		l.t.Fatal(err)
	}
}

func (l *mysqlGuardLab) held() bool {
	_, held := k8s.ReadDiskReadOnly(l.mock.CRDs[sourceClusterKey])
	return held
}

func TestMySQLGuardHoldsWhenTheDataFillsThePlan(t *testing.T) {
	lab := newMySQLGuardLab(t)
	lab.pods.data = 5*gib + 1
	lab.look()
	if lab.held() {
		t.Fatal("held on one reading")
	}
	lab.look()
	if !lab.held() {
		t.Fatal("a plan's disk full of data is not held")
	}
	for _, user := range []string{"admin", "excalibase_app", "excalibase_runtime"} {
		want := "REVOKE IF EXISTS INSERT, UPDATE, CREATE, CREATE TEMPORARY TABLES, ALTER, INDEX ON `app\\_db`.* FROM '" + user + "'@'%'"
		if lab.pods.did(want) == 0 {
			t.Errorf("missing %q in %v", want, lab.pods.ran)
		}
	}
	if lab.pods.did("KILL 41") != 1 || lab.pods.did("KILL 42") != 1 {
		t.Errorf("open sessions keep their rights until they reconnect: %v", lab.pods.ran)
	}
	if !lab.notices.last().held {
		t.Error("the owners were not told")
	}
}

func TestMySQLGuardHoldsBeforeTheVolumeIsFull(t *testing.T) {
	lab := newMySQLGuardLab(t)
	lab.pods.free = gib - 1
	lab.look()
	lab.look()
	if !lab.held() {
		t.Fatal("under 1GiB free and not held")
	}
}

// Deleted rows stay in the files; the space they leave is reused, so it does not count.
func TestMySQLGuardCountsDeletedRowsAsRoomAndLifts(t *testing.T) {
	lab := newMySQLGuardLab(t)
	lab.pods.data = 5*gib + 1
	lab.look()
	lab.look()
	lab.pods.dataFree = gib
	lab.clock = lab.clock.Add(guardHold)
	lab.look()
	lab.look()
	if lab.held() {
		t.Fatal("still held after the customer deleted a fifth of the data")
	}
	for _, user := range []string{"admin", "excalibase_app", "excalibase_runtime"} {
		if lab.pods.did("GRANT ALL PRIVILEGES ON `app\\_db`.* TO '"+user+"'@'%'") != 1 {
			t.Errorf("%s did not get its rights back: %v", user, lab.pods.ran)
		}
	}
	if lab.notices.last().held {
		t.Error("the owners were not told it is over")
	}
}

// A password reset or reconcile grants everything again; the hold takes it back.
func TestMySQLGuardTakesTheRightsBackWhileHeld(t *testing.T) {
	lab := newMySQLGuardLab(t)
	lab.pods.data = 6 * gib
	lab.look()
	lab.look()
	before := lab.pods.did("REVOKE")
	lab.clock = lab.clock.Add(guardIdle)
	lab.look()
	if lab.pods.did("REVOKE") <= before {
		t.Fatal("a grant made during the hold would stay")
	}
}

func TestMySQLGuardChangesNothingItCannotReadOrDoesNotWatch(t *testing.T) {
	lab := newMySQLGuardLab(t)
	lab.pods.data = 6 * gib
	lab.pods.broken = true
	lab.look()
	lab.look()
	if lab.held() {
		t.Fatal("held without a reading")
	}
	lab.pods.broken = false
	lab.pods.data = 9 * gib
	lab.mock.CRDs[sourceClusterKey].SetAnnotations(nil)
	lab.look()
	lab.look()
	if lab.held() || len(lab.pods.ran) != 0 {
		t.Fatal("a database made before disk room was touched")
	}
}

// A restored database has its own data: it keeps the room its volume was made with, not the hold.
func TestMySQLReplacementClusterKeepsItsRoomAndCarriesNoHold(t *testing.T) {
	lab := newMySQLGuardLab(t)
	cluster := k8s.WithMySQLDiskReadOnly(lab.mock.CRDs[sourceClusterKey], k8s.DiskReadOnly{Since: lab.clock})
	fresh := freshMySQLCluster(cluster)
	if _, held := k8s.ReadDiskReadOnly(fresh); held {
		t.Fatal("the hold was carried into the restored cluster")
	}
	if !k8s.HasDiskRoom(fresh) {
		t.Fatal("the restored cluster forgot its disk room: nothing would purge its logs")
	}
}

// The operator's switch for the guard lifts what it holds and holds nothing new.
func TestMySQLGuardSwitchedOffLiftsItsHold(t *testing.T) {
	lab := newMySQLGuardLab(t)
	lab.pods.data = 6 * gib
	lab.look()
	lab.look()
	lab.guard.SwitchOff()
	lab.look()
	lab.look()
	if lab.held() || lab.pods.did("GRANT ALL PRIVILEGES") != 3 {
		t.Fatalf("still held, ran %v", lab.pods.ran)
	}
}

// One measure for the meter and the guard: the files, less what deleted rows left in them.
func TestMySQLDataIsTheFilesLessTheRoomInThem(t *testing.T) {
	got, err := parseMySQLData("2097152\n1073741824\n")
	if err != nil || got != gib {
		t.Fatalf("data = %d, %v; want 1GiB", got, err)
	}
	for _, bad := range []string{"", "2097152\n", "x\n1\n"} {
		if _, err := parseMySQLData(bad); err == nil {
			t.Errorf("%q was read as a size", bad)
		}
	}
}

// The data is small and the disk is nearly full: the platform's own logs did that. The owner is
// not asked to delete anything, and staff hear before the database is held.
func TestMySQLGuardSaysWhenOurLogsFilledTheDisk(t *testing.T) {
	lab := newMySQLGuardLab(t)
	alerts := NewAlertingService(t.TempDir())
	lab.guard.SetAlerts(alerts, nil)
	open := func() int { return len(alerts.GetActiveAlertsForProject("")) }
	lab.pods.free = 2*gib - 1
	lab.look()
	if open() != 1 || lab.held() {
		t.Fatalf("alerts %d, held %v: staff are told while there is still room", open(), lab.held())
	}
	lab.pods.free = gib - 1
	lab.look()
	lab.look()
	if !lab.held() || !lab.notices.last().uploads {
		t.Fatalf("held %v, told %+v: the logs are ours", lab.held(), lab.notices.last())
	}
}

func TestMySQLGuardAsksTheOwnerToDeleteWhenTheDataFilledIt(t *testing.T) {
	lab := newMySQLGuardLab(t)
	alerts := NewAlertingService(t.TempDir())
	lab.guard.SetAlerts(alerts, nil)
	lab.pods.data, lab.pods.free = 5*gib+1, gib-1
	lab.look()
	lab.look()
	if !lab.held() || lab.notices.last().uploads || len(alerts.GetActiveAlertsForProject("")) != 0 {
		t.Fatalf("held %v, told %+v", lab.held(), lab.notices.last())
	}
}

// Back from an outage with almost no room left, one reading is enough.
func TestMySQLGuardHoldsOnOneReadingWhenAlmostFull(t *testing.T) {
	lab := newMySQLGuardLab(t)
	lab.pods.free = gib/2 + gib/8
	lab.look()
	if !lab.held() {
		t.Fatal("waited for a second reading with under 0.75GiB free")
	}
}
