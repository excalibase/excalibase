package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// usageLab is a disk lab whose alerts are stamped with its own clock. It starts at noon, so that no test
// crosses midnight by the hour it is run at.
func newUsageLab(t *testing.T, recipients ...string) *diskLab {
	lab := newDiskLab(t, recipients...)
	lab.alerts.now = func() time.Time { return lab.clock }
	return lab
}

func (l *diskLab) readCPU(percent float64, times int) {
	for i := 0; i < times; i++ {
		l.alerts.CheckMetrics(&domain.DatabaseMetrics{ProjectID: "p1", MetricsAvailable: true, CPUUsagePercent: &percent})
	}
}

func (l *diskLab) readConnections(percent float64, times int) {
	for i := 0; i < times; i++ {
		l.alerts.CheckMetrics(&domain.DatabaseMetrics{ProjectID: "p1", MetricsAvailable: true, ConnectionsUsedPercent: &percent})
	}
}

func (l *diskLab) flush() { l.notices.Flush(context.Background()) }

func (l *diskLab) advance(d time.Duration) { l.clock = l.clock.Add(d) }

func TestConnectionsAlertIsMailedOnceToEveryOwnerAndAdmin(t *testing.T) {
	lab := newUsageLab(t, "owner@example.test", "admin@example.test")
	lab.readConnections(95, 2)
	lab.flush()
	if len(lab.sender.sent) != 0 {
		t.Fatalf("mailed before the alert was raised: %v", lab.subjects())
	}
	lab.readConnections(95, 1)
	lab.flush()
	lab.flush()
	if len(lab.sender.sent) != 2 {
		t.Fatalf("mails %v, want one for each of two people", lab.subjects())
	}
	msg := lab.sender.sent[0]
	if !strings.Contains(msg.Subject, `"Shop"`) || !strings.Contains(msg.Subject, "connections") || msg.Tags["kind"] != "database-connections" {
		t.Fatalf("subject %q tags %v", msg.Subject, msg.Tags)
	}
	for _, want := range []string{"95%", "connection pool", "https://studio.example.test/project/p1"} {
		if !strings.Contains(msg.TextBody, want) {
			t.Errorf("body lacks %q:\n%s", want, msg.TextBody)
		}
	}
	for _, internal := range []string{"max_connections", "cnpg", "ns-p1"} {
		if strings.Contains(msg.TextBody, internal) {
			t.Errorf("body names %q", internal)
		}
	}
}

func TestConnectionsClosedBelowEightyAndRaisedAgainIsMailedAgain(t *testing.T) {
	lab := newUsageLab(t, "owner@example.test")
	lab.readConnections(95, 3)
	lab.flush()
	lab.readConnections(70, 1)
	lab.flush()
	lab.readConnections(95, 3)
	lab.flush()
	if len(lab.sender.sent) != 2 {
		t.Fatalf("mails %v, want one for each time it was raised", lab.subjects())
	}
}

// EXC-1144 owner decision: CPU mail only once the alert has been open for 15 minutes.
func TestCPUMailWaitsFifteenMinutesAfterTheAlertIsRaised(t *testing.T) {
	lab := newUsageLab(t, "owner@example.test")
	lab.readCPU(97, 5)
	lab.flush()
	lab.advance(14*time.Minute + 59*time.Second)
	lab.flush()
	if len(lab.sender.sent) != 0 {
		t.Fatalf("mailed at 14m59s: %v", lab.subjects())
	}
	lab.advance(2 * time.Second)
	lab.flush()
	lab.flush()
	if len(lab.sender.sent) != 1 {
		t.Fatalf("mails %v, want exactly one at 15 minutes", lab.subjects())
	}
	msg := lab.sender.sent[0]
	if msg.Subject != `Your database "Shop" has used over 90% of its CPU for 15 minutes` || msg.Tags["kind"] != "database-cpu" {
		t.Fatalf("subject %q tags %v", msg.Subject, msg.Tags)
	}
	for _, want := range []string{"slow queries", "write to support for a bigger size", "97%"} {
		if !strings.Contains(msg.TextBody, want) {
			t.Errorf("body lacks %q:\n%s", want, msg.TextBody)
		}
	}
}

func TestACPUAlertThatClosesBeforeFifteenMinutesIsNeverMailed(t *testing.T) {
	lab := newUsageLab(t, "owner@example.test")
	lab.readCPU(97, 5)
	lab.advance(10 * time.Minute)
	lab.flush()
	lab.readCPU(20, 1)
	lab.advance(10 * time.Minute)
	lab.flush()
	if len(lab.sender.sent) != 0 {
		t.Fatalf("mailed a spike that was over: %v", lab.subjects())
	}
}

func TestCPUMailIsOneADayPerProjectAndKind(t *testing.T) {
	lab := newUsageLab(t, "owner@example.test")
	lab.readCPU(97, 5)
	lab.advance(16 * time.Minute)
	lab.flush()
	lab.readCPU(10, 1)
	lab.flush()
	lab.readCPU(97, 5)
	lab.advance(16 * time.Minute)
	lab.flush()
	lab.flush()
	if len(lab.sender.sent) != 1 {
		t.Fatalf("mails %v, want one: the second alert came the same day", lab.subjects())
	}
	if lab.sender.sent[0].Tags["kind"] != "database-cpu" {
		t.Fatal("wrong kind")
	}
}

func TestACPUAlertThatStaysOpenForDaysIsMailedOnceNotEveryDay(t *testing.T) {
	lab := newUsageLab(t, "owner@example.test")
	lab.readCPU(97, 5)
	lab.advance(16 * time.Minute)
	lab.flush()
	lab.advance(26 * time.Hour)
	lab.flush()
	lab.advance(26 * time.Hour)
	lab.flush()
	if len(lab.sender.sent) != 1 {
		t.Fatalf("mails %v, want the one for this alert", lab.subjects())
	}
}

func TestANewCPUAlertOnALaterDayIsMailedAgain(t *testing.T) {
	lab := newUsageLab(t, "owner@example.test")
	lab.readCPU(97, 5)
	lab.advance(16 * time.Minute)
	lab.flush()
	lab.readCPU(10, 1)
	lab.readCPU(97, 5)
	lab.advance(25 * time.Hour)
	lab.flush()
	if len(lab.sender.sent) != 2 {
		t.Fatalf("mails %v, want one a day", lab.subjects())
	}
}

func TestMemoryMailIsSeparateFromCPUMail(t *testing.T) {
	lab := newUsageLab(t, "owner@example.test")
	for i := 0; i < 5; i++ {
		cpu, mem := 97.0, 96.0
		lab.alerts.CheckMetrics(&domain.DatabaseMetrics{ProjectID: "p1", MetricsAvailable: true, CPUUsagePercent: &cpu, MemoryUsagePercent: &mem})
	}
	lab.advance(16 * time.Minute)
	lab.flush()
	if len(lab.sender.sent) != 2 {
		t.Fatalf("mails %v, want one for CPU and one for memory", lab.subjects())
	}
	kinds := map[string]bool{lab.sender.sent[0].Tags["kind"]: true, lab.sender.sent[1].Tags["kind"]: true}
	if !kinds["database-cpu"] || !kinds["database-memory"] {
		t.Fatalf("kinds %v", kinds)
	}
}

func TestACPUMailThatFailsIsRetriedAndStillOnceADay(t *testing.T) {
	lab := newUsageLab(t, "owner@example.test")
	lab.sender.fail = errors.New("mailer down")
	lab.readCPU(97, 5)
	lab.advance(16 * time.Minute)
	lab.flush()
	if lab.sender.attempts != 1 || len(lab.sender.sent) != 0 {
		t.Fatalf("attempts %d sent %d", lab.sender.attempts, len(lab.sender.sent))
	}
	lab.sender.fail = nil
	lab.advance(2 * time.Minute)
	lab.flush()
	lab.flush()
	if len(lab.sender.sent) != 1 {
		t.Fatalf("mails %v, want the retry to be the one mail", lab.subjects())
	}
}

func oomState(at time.Time) []k8s.ContainerCrash {
	return []k8s.ContainerCrash{{PodUID: "u1", PodName: "db-1", Container: "postgres", RestartCount: 1,
		LastExit: &k8s.ContainerExit{Reason: "OOMKilled", ExitCode: 137, FinishedAt: at}}}
}

func TestADatabaseKilledForMemoryRaisesAnAlertAndOneMail(t *testing.T) {
	lab := newUsageLab(t, "owner@example.test")
	lab.notices.MemoryRestarts(context.Background(), lab.inst, oomState(lab.clock.Add(-2*time.Minute)))
	lab.flush()
	lab.notices.MemoryRestarts(context.Background(), lab.inst, oomState(lab.clock.Add(-2*time.Minute)))
	lab.flush()
	open := lab.alerts.GetActiveAlertsForProject("p1")
	if len(open) != 1 || open[0].Metric != "databaseMemoryRestart" || open[0].Message != memoryRestartWords {
		t.Fatalf("open = %+v", open)
	}
	if len(lab.sender.sent) != 1 {
		t.Fatalf("mails %v, want one", lab.subjects())
	}
	if got := lab.sender.sent[0].Subject; got != `Your database "Shop" restarted because it ran out of memory` {
		t.Fatalf("subject %q", got)
	}
}

func TestTheMemoryRestartAlertClosesThirtyMinutesAfterTheLastRestart(t *testing.T) {
	lab := newUsageLab(t, "owner@example.test")
	killedAt := lab.clock
	state := oomState(killedAt)
	lab.notices.MemoryRestarts(context.Background(), lab.inst, state)
	lab.advance(29*time.Minute + 59*time.Second)
	lab.notices.MemoryRestarts(context.Background(), lab.inst, state)
	if len(lab.alerts.GetActiveAlertsForProject("p1")) != 1 {
		t.Fatal("closed before 30 minutes")
	}
	lab.advance(2 * time.Second)
	lab.notices.MemoryRestarts(context.Background(), lab.inst, state)
	if open := lab.alerts.GetActiveAlertsForProject("p1"); len(open) != 0 {
		t.Fatalf("still open after 30 minutes: %+v", open)
	}
	again := oomState(lab.clock)
	lab.notices.MemoryRestarts(context.Background(), lab.inst, again)
	lab.flush()
	if len(lab.alerts.GetActiveAlertsForProject("p1")) != 1 {
		t.Fatal("a new restart did not raise a new alert")
	}
}

// A newer restart keeps the alert open: the half hour counts from the newest one.
func TestANewRestartKeepsTheMemoryAlertOpenAndIsNotAnotherMail(t *testing.T) {
	lab := newUsageLab(t, "owner@example.test")
	lab.notices.MemoryRestarts(context.Background(), lab.inst, oomState(lab.clock))
	lab.flush()
	lab.advance(25 * time.Minute)
	lab.notices.MemoryRestarts(context.Background(), lab.inst, oomState(lab.clock))
	lab.advance(25 * time.Minute)
	lab.notices.MemoryRestarts(context.Background(), lab.inst, oomState(lab.clock.Add(-25*time.Minute)))
	lab.flush()
	if len(lab.alerts.GetActiveAlertsForProject("p1")) != 1 || len(lab.sender.sent) != 1 {
		t.Fatalf("open %d mails %v", len(lab.alerts.GetActiveAlertsForProject("p1")), lab.subjects())
	}
}

// Only a container the OOM killer ended counts, and not one of a pod being replaced.
func TestOnlyAnOutOfMemoryKillOfAPodThatStaysRaisesIt(t *testing.T) {
	lab := newUsageLab(t, "owner@example.test")
	at := lab.clock
	cases := map[string][]k8s.ContainerCrash{
		"an error exit": {{Container: "postgres", LastExit: &k8s.ContainerExit{Reason: "Error", ExitCode: 1, FinishedAt: at}}},
		"a clean exit":  {{Container: "postgres", LastExit: &k8s.ContainerExit{Reason: "Completed", FinishedAt: at}}},
		"never exited":  {{Container: "postgres"}},
		"a pod being deleted": {{Container: "postgres", Deleting: true,
			LastExit: &k8s.ContainerExit{Reason: "OOMKilled", ExitCode: 137, FinishedAt: at}}},
		"an unknown time": {{Container: "postgres", LastExit: &k8s.ContainerExit{Reason: "OOMKilled", ExitCode: 137}}},
		"a restart long ago": {{Container: "postgres",
			LastExit: &k8s.ContainerExit{Reason: "OOMKilled", ExitCode: 137, FinishedAt: at.Add(-time.Hour)}}},
	}
	for name, states := range cases {
		lab.notices.MemoryRestarts(context.Background(), lab.inst, states)
		if open := lab.alerts.GetActiveAlertsForProject("p1"); len(open) != 0 {
			t.Fatalf("%s raised %+v", name, open)
		}
	}
}

type fakeRestarts struct {
	states []k8s.ContainerCrash
	err    error
	asked  []string
}

func (f *fakeRestarts) DatabaseContainerStates(_ context.Context, namespace string) ([]k8s.ContainerCrash, error) {
	f.asked = append(f.asked, namespace)
	return f.states, f.err
}

func TestTheSamplerReadsRestartsAndAnUnreadablePodLeavesTheAlertAsItIs(t *testing.T) {
	lab := newUsageLab(t, "owner@example.test")
	metrics := &MetricsService{}
	metrics.SetDiskNotices(lab.notices)
	source := &fakeRestarts{states: oomState(lab.clock)}
	metrics.SetRestartSource(source)
	metrics.tellCustomerOfRestart(context.Background(), lab.inst)
	if len(lab.alerts.GetActiveAlertsForProject("p1")) != 1 || source.asked[0] != "ns-p1" {
		t.Fatalf("open %v asked %v", lab.alerts.GetActiveAlertsForProject("p1"), source.asked)
	}
	source.states, source.err = nil, errors.New("api down")
	metrics.tellCustomerOfRestart(context.Background(), lab.inst)
	if len(lab.alerts.GetActiveAlertsForProject("p1")) != 1 {
		t.Fatal("a failed read closed the alert")
	}
	host := *lab.inst
	host.DeploymentMode = domain.ModeDocker
	asked := len(source.asked)
	metrics.tellCustomerOfRestart(context.Background(), &host)
	if len(source.asked) != asked {
		t.Fatal("a single-host database was looked up in Kubernetes")
	}
}

func TestAPausedProjectsUsageAndRestartAlertsAreClosed(t *testing.T) {
	lab := newUsageLab(t, "owner@example.test")
	lab.readCPU(97, 5)
	lab.readConnections(95, 3)
	lab.notices.MemoryRestarts(context.Background(), lab.inst, oomState(lab.clock))
	if len(lab.alerts.GetActiveAlertsForProject("p1")) != 3 {
		t.Fatal("setup")
	}
	paused := *lab.inst
	paused.Status = string(domain.StatusPaused)
	if err := lab.instances.Update(&paused); err != nil {
		t.Fatal(err)
	}
	lab.notices.ReconcileDisk(context.Background())
	if open := lab.alerts.GetActiveAlertsForProject("p1"); len(open) != 0 {
		t.Fatalf("still open for a paused project: %+v", open)
	}
}

// One tick of the loop reads the database containers too: a kill for lack of memory is an alert at once.
func TestSampleAllRaisesTheMemoryRestartAlert(t *testing.T) {
	metrics, _, alerts, _, _ := samplerFixture(t)
	instances := metrics.store
	metrics.SetDiskNotices(NewCustomerDiskNotices(alerts, instances, nil, nil, nil, DiskNoticeConfig{}))
	source := &fakeRestarts{states: oomState(time.Now().Add(-time.Minute))}
	metrics.SetRestartSource(source)
	metrics.SampleAll(context.Background())
	if open := alerts.GetActiveAlertsForProject("live-db"); len(open) != 1 || open[0].Metric != memoryRestartMetric {
		t.Fatalf("open = %+v", open)
	}
	if !slices.Contains(source.asked, "org-live-db") || slices.Contains(source.asked, "org-paused-db") || slices.Contains(source.asked, "org-host-db") {
		t.Fatalf("asked %v: want the running database, not the paused or single-host ones", source.asked)
	}
}

const memoryRestartWords = "Your database ran out of memory and restarted; your data is kept. " +
	"Run fewer connections or heavy queries at once, or write to support for a bigger size"
