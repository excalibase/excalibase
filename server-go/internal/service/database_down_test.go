package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1202: a database with no copy up reads as down, and staff are told. A short restart, a sleeping
// database and a database that is being worked on are not down.

type downLab struct {
	t        *testing.T
	svc      *MetricsService
	alerts   *AlertingService
	store    *storage.FileSystemStore
	pods     *fakeRestarts
	notified *staffTold
	asleep   bool
	asleepOf error
	asked    int
	changed  time.Time
	watch    *DatabaseDownWatch
}

type staffTold struct{ raised, messages []string }

func (r *staffTold) Notify(_ context.Context, change AlertChange) {
	if change.Raised != nil {
		r.raised = append(r.raised, change.Raised.ProjectID)
		r.messages = append(r.messages, change.Raised.Message)
	}
}

func newDownLab(t *testing.T, engine domain.DatabaseType) *downLab {
	t.Helper()
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Create(&domain.DatabaseInstance{ProjectID: "p1", OrgID: "org1", Namespace: "org1-p1",
		DBType: engine, DeploymentMode: domain.ModeK8s, Status: rowActive}); err != nil {
		t.Fatal(err)
	}
	lab := &downLab{t: t, store: store, alerts: NewAlertingService(t.TempDir()), notified: &staffTold{},
		pods: &fakeRestarts{}}
	lab.svc = NewMetricsService(store, k8s.NewMockClient(), t.TempDir())
	lab.svc.SetHistory(&fakeMetricsHistory{}, lab.alerts)
	lab.svc.SetRestartSource(lab.pods)
	lab.watch = NewDatabaseDownWatch(lab.alerts, func(context.Context, *domain.DatabaseInstance) (ClusterLook, error) {
		lab.asked++
		return ClusterLook{Asleep: lab.asleep, ChangedAt: lab.changed}, lab.asleepOf
	}, time.Now)
	lab.watch.SetNotifier(lab.notified)
	lab.svc.SetDatabaseDownWatch(lab.watch)
	return lab
}

func (l *downLab) copies(container string, ready ...bool) {
	states := make([]k8s.ContainerCrash, 0, len(ready))
	for _, up := range ready {
		states = append(states, k8s.ContainerCrash{Container: container, Ready: up})
	}
	l.pods.states = states
}

func (l *downLab) samples(n int) {
	for range n {
		l.svc.SampleAll(context.Background())
	}
}

func (l *downLab) state() string {
	l.t.Helper()
	states, err := l.alerts.DatabaseStates(context.Background())
	if err != nil {
		l.t.Fatal(err)
	}
	return states["p1"]
}

func (l *downLab) down() bool {
	l.t.Helper()
	return l.state() == domain.DatabaseDown
}

func (l *downLab) status(status string) {
	l.t.Helper()
	row, err := l.store.FindByProjectID("p1")
	if err != nil {
		l.t.Fatal(err)
	}
	row.Status = status
	if err := l.store.Update(row); err != nil {
		l.t.Fatal(err)
	}
}

func TestADatabaseWithNoCopyUpReadsDownAndStaffAreToldOnce(t *testing.T) {
	for name, c := range map[string]struct {
		engine    domain.DatabaseType
		container string
		copies    []bool
	}{
		"postgres, pods gone":           {domain.PostgreSQL, "postgres", nil},
		"postgres, three copies not up": {domain.PostgreSQL, "postgres", []bool{false, false, false}},
		"mysql, pod not ready":          {domain.MySQL, "mysqld", []bool{false}},
		"only a sidecar is still ready": {domain.PostgreSQL, "documentdb-gateway", []bool{true}},
		"documentdb, postgres not up":   {domain.PostgreSQL, "postgres", []bool{false}},
	} {
		t.Run(name, func(t *testing.T) {
			lab := newDownLab(t, c.engine)
			lab.copies(c.container, c.copies...)
			lab.samples(downAfterReadings + 3)
			if !lab.down() {
				t.Fatal("not read as down")
			}
			if len(lab.notified.raised) != 1 {
				t.Fatalf("staff told %d times, want once", len(lab.notified.raised))
			}
		})
	}
}

func TestOneCopyUpIsNotDown(t *testing.T) {
	lab := newDownLab(t, domain.PostgreSQL)
	lab.copies("postgres", false, true, false)
	lab.samples(downAfterReadings + 1)
	if lab.down() {
		t.Fatal("a database with a copy up read as down")
	}
}

func TestAShortRestartIsNotDown(t *testing.T) {
	lab := newDownLab(t, domain.PostgreSQL)
	for range 3 {
		lab.copies("postgres")
		lab.samples(4) // four minutes: a number of its own, so a shorter threshold fails here
		lab.copies("postgres", true)
		lab.samples(1)
	}
	if lab.down() || len(lab.notified.raised) != 0 {
		t.Fatal("a restart raised the alarm")
	}
}

func TestACopyComingBackEndsIt(t *testing.T) {
	lab := newDownLab(t, domain.PostgreSQL)
	lab.copies("postgres")
	lab.samples(downAfterReadings)
	lab.copies("postgres", true)
	lab.samples(1)
	if lab.down() {
		t.Fatal("still down with a copy up")
	}
}

func TestADatabaseNotMeantToRunIsNotDown(t *testing.T) {
	for _, status := range []string{"PROVISIONING", "PAUSING", "PAUSED", "RESUMING", "RESTORING", "UPGRADING", "PENDING_DELETION", "DELETING", "FAILED"} {
		t.Run(status, func(t *testing.T) {
			lab := newDownLab(t, domain.PostgreSQL)
			lab.status(status)
			lab.samples(downAfterReadings + 1)
			if lab.down() {
				t.Fatalf("a %s database read as down", status)
			}
		})
	}
}

func TestPausingADownDatabaseEndsTheAlert(t *testing.T) {
	lab := newDownLab(t, domain.PostgreSQL)
	lab.samples(downAfterReadings)
	lab.status("PAUSED")
	lab.samples(1)
	if lab.down() {
		t.Fatal("a paused database still reads as down")
	}
}

// What a database did while it slept is not counted against it when it wakes: the wake has its own five looks.
func TestAWakingDatabaseIsNotDownForTheLooksItSlept(t *testing.T) {
	for _, slept := range []int{4, 9} {
		lab := newDownLab(t, domain.PostgreSQL)
		lab.asleep = true
		lab.samples(slept)
		lab.asleep = false
		lab.samples(downAfterReadings - 1)
		if lab.down() || len(lab.notified.raised) != 0 {
			t.Fatalf("asleep for %d looks, then %d looks waking: down", slept, downAfterReadings-1)
		}
		lab.samples(1)
		if !lab.down() {
			t.Fatalf("asleep for %d looks: a wake that never ends is down after %d looks", slept, downAfterReadings)
		}
	}
}

func TestADownDatabasePutToSleepIsNoLongerDown(t *testing.T) {
	lab := newDownLab(t, domain.PostgreSQL)
	lab.samples(downAfterReadings)
	lab.asleep = true
	lab.samples(1)
	if lab.state() != "" {
		t.Fatalf("a sleeping database reads %q", lab.state())
	}
}

// A resize, plan change or upgrade restarts copies, sometimes for long: nothing is counted while one runs.
func TestADatabaseBeingChangedIsNotDown(t *testing.T) {
	for _, engine := range []domain.DatabaseType{domain.PostgreSQL, domain.MySQL} {
		lab := newDownLab(t, engine)
		lab.changed = time.Now()
		lab.samples(3 * downAfterReadings)
		if lab.down() || len(lab.notified.raised) != 0 {
			t.Fatalf("%s: down while being changed", engine)
		}
		lab.changed = time.Now().Add(-changeGrace - time.Minute)
		lab.samples(downAfterReadings - 1)
		if lab.down() {
			t.Fatalf("%s: looks made during the change were counted", engine)
		}
		lab.samples(1)
		if !lab.down() {
			t.Fatalf("%s: a change that left nothing up is down once the grace is over", engine)
		}
	}
}

// A change made to mend a down database does not make it read as running.
func TestAChangeDoesNotEndADown(t *testing.T) {
	lab := newDownLab(t, domain.PostgreSQL)
	lab.samples(downAfterReadings)
	lab.changed = time.Now()
	lab.samples(1)
	if !lab.down() {
		t.Fatalf("state %q", lab.state())
	}
}

// The alert is shown to the customer as it is, and mailed to staff as it is.
func TestTheDownAlertNamesTheProjectToStaffOnly(t *testing.T) {
	lab := newDownLab(t, domain.PostgreSQL)
	lab.samples(downAfterReadings)
	for _, alert := range lab.alerts.GetActiveAlerts() {
		if strings.Contains(alert.Message, "p1") {
			t.Fatalf("the customer reads %q", alert.Message)
		}
	}
	if len(lab.notified.messages) != 1 || !strings.Contains(lab.notified.messages[0], "p1") {
		t.Fatalf("staff read %q", lab.notified.messages)
	}
}

func TestAnUpDatabaseIsNeverAskedAbout(t *testing.T) {
	lab := newDownLab(t, domain.PostgreSQL)
	lab.copies("postgres", true)
	lab.samples(2 * downAfterReadings)
	if lab.asked != 0 {
		t.Fatalf("asked %d times", lab.asked)
	}
}

// A database that cannot be read is neither running nor down: it is unknown.
func TestADatabaseThatCannotBeReadIsUnknown(t *testing.T) {
	lab := newDownLab(t, domain.PostgreSQL)
	lab.pods.err = errors.New("api down")
	lab.samples(unknownAfterReadings - 1)
	if lab.state() != "" {
		t.Fatalf("one failed read is already %q", lab.state())
	}
	lab.samples(1)
	if lab.state() != domain.DatabaseUnknown {
		t.Fatalf("state %q", lab.state())
	}
	if len(lab.notified.raised) != 0 {
		t.Fatal("an unreadable cluster mailed staff once per database")
	}
	lab.pods.err = nil
	lab.copies("postgres", true)
	lab.samples(1)
	if lab.state() != "" {
		t.Fatalf("still %q with a copy up", lab.state())
	}
}

func TestADownDatabaseThatCannotBeReadIsUnknownAndDownAgainOnceRead(t *testing.T) {
	lab := newDownLab(t, domain.PostgreSQL)
	lab.samples(downAfterReadings)
	lab.pods.err = errors.New("api down")
	lab.samples(unknownAfterReadings)
	if lab.state() != domain.DatabaseUnknown {
		t.Fatalf("state %q", lab.state())
	}
	lab.pods.err = nil
	lab.samples(1)
	if !lab.down() || len(lab.notified.raised) != 1 {
		t.Fatalf("state %q, staff told %d times", lab.state(), len(lab.notified.raised))
	}
}

func TestADatabaseWhoseSleepCannotBeReadIsUnknownNotDown(t *testing.T) {
	lab := newDownLab(t, domain.PostgreSQL)
	lab.asleepOf = errors.New("api down")
	lab.samples(downAfterReadings + unknownAfterReadings)
	if lab.state() != domain.DatabaseUnknown {
		t.Fatalf("state %q", lab.state())
	}
	lab.asleepOf = nil
	lab.samples(downAfterReadings)
	if !lab.down() {
		t.Fatalf("state %q once the cluster answered", lab.state())
	}
}

func TestPausingAnUnreadableDatabaseEndsTheUnknown(t *testing.T) {
	lab := newDownLab(t, domain.PostgreSQL)
	lab.pods.err = errors.New("api down")
	lab.samples(unknownAfterReadings)
	lab.status("PAUSED")
	lab.samples(1)
	if lab.state() != "" {
		t.Fatalf("a paused database reads %q", lab.state())
	}
}

func TestASingleHostContainerThatCannotBeReadIsUnknown(t *testing.T) {
	lab := newDownLab(t, domain.PostgreSQL)
	row, err := lab.store.FindByProjectID("p1")
	if err != nil {
		t.Fatal(err)
	}
	row.DeploymentMode = domain.ModeDocker
	if err := lab.store.Update(row); err != nil {
		t.Fatal(err)
	}
	lab.svc.SetSingleHost(&oneContainer{err: errors.New("daemon down")})
	lab.samples(unknownAfterReadings)
	if lab.state() != domain.DatabaseUnknown {
		t.Fatalf("state %q", lab.state())
	}
}

func TestASingleHostDatabaseWhoseContainerStoppedReadsDown(t *testing.T) {
	lab := newDownLab(t, domain.PostgreSQL)
	row, err := lab.store.FindByProjectID("p1")
	if err != nil {
		t.Fatal(err)
	}
	row.DeploymentMode = domain.ModeDocker
	if err := lab.store.Update(row); err != nil {
		t.Fatal(err)
	}
	host := &oneContainer{}
	lab.svc.SetSingleHost(host)
	lab.samples(downAfterReadings)
	if !lab.down() || lab.asked != 0 {
		t.Fatalf("down=%v asked=%d", lab.down(), lab.asked)
	}
	host.running = true
	lab.samples(1)
	if lab.down() {
		t.Fatal("still down with the container running")
	}
}

type oneContainer struct {
	running bool
	err     error
}

func (o *oneContainer) DatabaseFigures(context.Context, *domain.DatabaseInstance) (SingleHostFigures, error) {
	return SingleHostFigures{Running: o.running}, o.err
}

// EXC-1241: every write fails while the primary does not serve, however many replicas are up.
func TestADeadPrimaryWithReplicasUpReadsDown(t *testing.T) {
	for name, c := range map[string]struct {
		engine    domain.DatabaseType
		container string
		copies    []k8s.ContainerCrash
	}{
		"postgres, primary not ready": {domain.PostgreSQL, "postgres", []k8s.ContainerCrash{
			{Role: "primary"}, {Role: "replica", Ready: true}, {Role: "replica", Ready: true}}},
		"postgres, primary's pod gone": {domain.PostgreSQL, "postgres", []k8s.ContainerCrash{
			{Role: "replica", Ready: true}, {Role: "replica", Ready: true}}},
		"mysql, primary not ready": {domain.MySQL, "mysqld", []k8s.ContainerCrash{
			{Role: "primary"}, {Role: "replica", Ready: true}}},
	} {
		t.Run(name, func(t *testing.T) {
			lab := newDownLab(t, c.engine)
			for i := range c.copies {
				c.copies[i].Container = c.container
			}
			lab.pods.states = c.copies
			lab.samples(downAfterReadings - 1)
			if lab.down() {
				t.Fatal("down before a failover had its time")
			}
			lab.samples(1)
			if !lab.down() {
				t.Fatal("not read as down")
			}
		})
	}
}

func TestAServingPrimaryWithAReplicaDownIsNotDown(t *testing.T) {
	lab := newDownLab(t, domain.PostgreSQL)
	lab.pods.states = []k8s.ContainerCrash{
		{Container: "postgres", Role: "primary", Ready: true}, {Container: "postgres", Role: "replica"}}
	lab.samples(downAfterReadings + 1)
	if lab.down() {
		t.Fatal("read as down")
	}
}
