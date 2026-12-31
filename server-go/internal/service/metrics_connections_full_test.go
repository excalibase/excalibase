package service

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const (
	collectorDown = "cnpg_collector_up{cluster=\"m-db-postgres\"} 0\n"
	ownTitle      = "postgres: app shop 10.42.0.9(51234) idle\n"
	serverTitle   = "/usr/lib/postgresql/17/bin/postgres -D /var/lib/postgresql/data/pgdata\n"
	workerTitle   = "postgres: checkpointer \n"
	halfTitle     = "postgres: app shop 203.0.113.9(4242) authentication\n"
)

// refusedLook is a full server's answer: each title stands behind its process number.
func refusedLook(own, silent, half int) string { return refusedFrom(100, own, silent, half) }

// refusedFrom numbers the unsigned connections from first: another first is other connections.
func refusedFrom(first, own, silent, half int) string {
	var out strings.Builder
	out.WriteString("refused\n1 /controller/manager instance run\n20 " + serverTitle + "21 " + workerTitle)
	line := func(pid int, title string) { out.WriteString(strconv.Itoa(pid) + " " + title) }
	for i := 0; i < silent; i++ {
		line(first+i, serverTitle)
	}
	for i := 0; i < half; i++ {
		line(first+silent+i, halfTitle)
	}
	for i := 0; i < own; i++ {
		line(50000+i, ownTitle)
	}
	return out.String()
}

// mysqlAnswer is MySQL's answer: the counts, then the number of each connection that has not signed in.
func mysqlAnswer(first, total, unsigned, most int) string {
	out := fmt.Sprintf("%d\t%d\t%d\n", total, unsigned, most)
	for i := 0; i < unsigned; i++ {
		out += strconv.Itoa(first+i) + "\n"
	}
	return out
}

func isLook(cmd []string) bool { return len(cmd) > 2 && cmd[0] == "sh" }

type fullLab struct {
	svc    *MetricsService
	alerts *AlertingService
	id     string
}

func postgresFull(t *testing.T, documentDB bool, answer func(pod string) (string, error)) fullLab {
	t.Helper()
	svc, mock := setupMetricsCollectTest(t)
	inst, _ := svc.store.FindByProjectID("m-db")
	inst.DocumentDB, inst.Status, inst.DBType = documentDB, "ACTIVE", domain.PostgreSQL
	if err := svc.store.Update(inst); err != nil {
		t.Fatal(err)
	}
	mock.ExecAnswerInPod = func(pod string, cmd []string) (string, error) {
		if isLook(cmd) {
			return answer(pod)
		}
		return exporterHead + collectorDown, nil
	}
	return fullSampling(t, svc, "m-db")
}

func mysqlFull(t *testing.T, answer func(pod string) (string, error)) fullLab {
	t.Helper()
	svc, mock := setupMySQLMetricsTest(t, domain.Free)
	mock.Pods["org-my"] = []corev1.Pod{mocoPod("org-my", "moco-my-mysql-0", "primary", "500m", "1Gi")}
	mock.ExecAnswerInPod = func(pod string, cmd []string) (string, error) {
		if isLook(cmd) {
			return answer(pod)
		}
		return dfOutput("1048576", "524288"), nil
	}
	return fullSampling(t, svc, "my")
}

func fullSampling(t *testing.T, svc *MetricsService, id string) fullLab {
	alerts := NewAlertingService(t.TempDir())
	svc.SetHistory(&fakeMetricsHistory{}, alerts)
	svc.stillUnsignedAfter = 0
	svc.SetOpenToAnyAddress(func(context.Context, *domain.DatabaseInstance) (bool, error) { return true, nil })
	return fullLab{svc, alerts, id}
}

func (l fullLab) minutes(n int) map[string]bool {
	for i := 0; i < n; i++ {
		l.svc.SampleAll(context.Background())
	}
	return openProjectMetrics(l.alerts, l.id)
}

func says(out string) func(string) (string, error) {
	return func(string) (string, error) { return out, nil }
}

// databaseTypes are the types the platform knows, read from the source so that a new one is found.
func databaseTypes(t *testing.T) map[string]string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "../domain/enums.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]string{"DocumentDB": "POSTGRESQL"}
	ast.Inspect(file, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		if kind, ok := spec.Type.(*ast.Ident); ok && kind.Name == "DatabaseType" {
			found[spec.Names[0].Name] = strings.Trim(spec.Values[0].(*ast.BasicLit).Value, `"`)
		}
		return true
	})
	if len(found) < 3 {
		t.Fatalf("types = %v", found)
	}
	return found
}

func TestAFullDatabaseStillRaisesTheAlarm(t *testing.T) {
	full := map[string]func(*testing.T) fullLab{
		"PostgreSQL": func(t *testing.T) fullLab { return postgresFull(t, false, says(refusedLook(8, 250, 0))) },
		"DocumentDB": func(t *testing.T) fullLab { return postgresFull(t, true, says(refusedLook(8, 0, 60))) },
		"MySQL":      func(t *testing.T) fullLab { return mysqlFull(t, says(mysqlAnswer(100, 101, 99, 100))) },
	}
	for name := range databaseTypes(t) {
		t.Run(name, func(t *testing.T) {
			build := full[name]
			if build == nil {
				t.Fatalf("%s has no figure for its connections: a full one warns nobody", name)
			}
			lab := build(t)
			if open := lab.minutes(2); open[strangersMetric] {
				t.Fatal("raised after two readings, want three")
			}
			if open := lab.minutes(1); !open[strangersMetric] || open[connectionsMetric] {
				t.Fatalf("open = %v, want only the strangers' alert", open)
			}
		})
	}
}

func TestTheCustomersOwnFullPoolIsNeverCalledStrangers(t *testing.T) {
	labs := map[string]fullLab{
		"Postgres, refused in a retry storm": postgresFull(t, false, says(refusedLook(57, 20, 6))),
		"Postgres, answered":                 postgresFull(t, false, says("answered 57 60\n")),
		"DocumentDB":                         postgresFull(t, true, says(refusedLook(57, 3, 0))),
		"MySQL":                              mysqlFull(t, says(mysqlAnswer(100, 101, 4, 100))),
	}
	for name, lab := range labs {
		t.Run(name, func(t *testing.T) {
			if open := lab.minutes(3); open[strangersMetric] || !open[connectionsMetric] {
				t.Fatalf("open = %v, want today's connections alert only", open)
			}
		})
	}
}

func TestADatabaseThatIsNotFullRaisesNothing(t *testing.T) {
	down := func(string) (string, error) { return "", errors.New("FATAL: the database system is starting up") }
	labs := map[string]fullLab{
		"Postgres starting": postgresFull(t, false, down), "MySQL starting": mysqlFull(t, down),
		"empty answer": postgresFull(t, false, says("")), "MySQL odd answer": mysqlFull(t, says("a b c")),
		"MySQL huge answer": mysqlFull(t, says(strings.Repeat("9", 1<<16)+" 1 1")),
		"calm":              postgresFull(t, false, says("answered 3 60")), "MySQL calm": mysqlFull(t, says("3 2 100")),
	}
	for name, lab := range labs {
		t.Run(name, func(t *testing.T) {
			if open := lab.minutes(4); len(open) != 0 {
				t.Fatalf("open = %v, want none", open)
			}
		})
	}
}

func TestAPausedDatabaseIsNotAskedAndItsWarningCloses(t *testing.T) {
	lab := postgresFull(t, false, says(refusedLook(0, 250, 0)))
	lab.minutes(3)
	inst, _ := lab.svc.store.FindByProjectID(lab.id)
	inst.Status = string(domain.StatusPaused)
	if err := lab.svc.store.Update(inst); err != nil {
		t.Fatal(err)
	}
	lab.svc.SetDiskNotices(NewCustomerDiskNotices(lab.alerts, lab.svc.store, nil, nil, nil, DiskNoticeConfig{}))
	if open := lab.minutes(1); len(open) != 0 {
		t.Fatalf("open = %v for a paused project", open)
	}
}

func TestOnlyADatabaseOpenToAnyAddressIsToldOfStrangers(t *testing.T) {
	for name, tc := range map[string]struct {
		open           bool
		err            error
		strangers, own bool
	}{"listed or closed": {false, nil, false, true}, "setting not readable": {true, errors.New("down"), false, false}, "open": {true, nil, true, false}} {
		t.Run(name, func(t *testing.T) {
			lab := postgresFull(t, false, says(refusedLook(0, 250, 0)))
			lab.svc.SetOpenToAnyAddress(func(context.Context, *domain.DatabaseInstance) (bool, error) { return tc.open, tc.err })
			if open := lab.minutes(3); open[strangersMetric] != tc.strangers || open[connectionsMetric] != tc.own {
				t.Fatalf("open = %v", open)
			}
		})
	}
}

// After a failover the first pod is a copy: the server that is full is another one.
func TestAFullServerThatIsNotTheFirstPodStillRaises(t *testing.T) {
	svc, mock := setupMetricsCollectTest(t)
	mock.SetupPostgreSQLMock("m-db", "org-m-db", 3)
	inst, _ := svc.store.FindByProjectID("m-db")
	inst.Tier, inst.Status, inst.DBType = domain.Standard, "ACTIVE", domain.PostgreSQL
	if err := svc.store.Update(inst); err != nil {
		t.Fatal(err)
	}
	second := domain.NewInfraNames("m-db").PostgresPod(2)
	mock.ExecAnswerInPod = func(pod string, cmd []string) (string, error) {
		switch {
		case isLook(cmd):
			return refusedLook(1, 250, 0), nil
		case pod == second:
			return exporterHead + collectorDown, nil
		}
		return exporterHead + "cnpg_backends_total{state=\"idle\",datname=\"app\"} 2\ncnpg_pg_settings_setting{name=\"max_connections\"} 100\n", nil
	}
	if open := fullSampling(t, svc, "m-db").minutes(3); !open[strangersMetric] {
		t.Fatalf("open = %v, want the strangers' alert", open)
	}
}

// The first server can be too full to give the exporter a figure while the full one is a copy.
func TestCopiesAreAskedWhenTheFirstServerGivesNoFigure(t *testing.T) {
	svc, mock := setupMetricsCollectTest(t)
	mock.SetupPostgreSQLMock("m-db", "org-m-db", 3)
	inst, _ := svc.store.FindByProjectID("m-db")
	inst.Tier, inst.Status, inst.DBType = domain.Standard, "ACTIVE", domain.PostgreSQL
	if err := svc.store.Update(inst); err != nil {
		t.Fatal(err)
	}
	second := domain.NewInfraNames("m-db").PostgresPod(2)
	mock.ExecAnswerInPod = func(pod string, cmd []string) (string, error) {
		switch {
		case !isLook(cmd):
			return exporterHead + collectorDown, nil
		case pod == second:
			return refusedLook(1, 250, 0), nil
		}
		return "answered 3 100", nil
	}
	if open := fullSampling(t, svc, "m-db").minutes(3); !open[strangersMetric] {
		t.Fatalf("open = %v, want the strangers' alert", open)
	}
}

func TestTheStrangersMailNamesTheAddressListAndComesOnceADay(t *testing.T) {
	lab := newUsageLab(t, "owner@example.test")
	full := &domain.DatabaseMetrics{ProjectID: "p1", MetricsAvailable: true, ConnectionsUsedPercent: float64Ptr(100), ConnectionsHeldUnsigned: true}
	for round := 0; round < 3; round++ {
		for i := 0; i < 3; i++ {
			lab.alerts.CheckMetrics(full)
		}
		lab.flush()
		lab.readConnections(5, 1)
	}
	if len(lab.sender.sent) != 1 {
		t.Fatalf("mails %v, want one for three times full in a day", lab.subjects())
	}
	msg := lab.sender.sent[0]
	for _, want := range []string{"never sign in", "Connect tab", "From the internet", "Allow any address", "add the addresses", "already open keep working"} {
		if !strings.Contains(msg.Subject+msg.TextBody, want) {
			t.Errorf("mail lacks %q:\n%s", want, msg.TextBody)
		}
	}
	for _, wrong := range []string{"pool", "plan", "%"} {
		if strings.Contains(msg.TextBody, wrong) {
			t.Errorf("mail says %q:\n%s", wrong, msg.TextBody)
		}
	}
}

// Studio's line says what to do, in words that hold on Kubernetes and on a single host.
func TestTheStrangersLineSaysWhatToDo(t *testing.T) {
	lab := postgresFull(t, false, says(refusedLook(0, 250, 0)))
	lab.minutes(3)
	open := lab.alerts.GetActiveAlertsForProject(lab.id)
	want := "Connections that never sign in fill the database, so new logins can be refused. Allow only your own addresses to reach its port"
	if len(open) != 1 || open[0].Message != want {
		t.Fatalf("open = %+v", open)
	}
}

type hangingLook struct {
	k8s.KubeClient
	left  time.Duration
	looks int
}

func (h *hangingLook) ExecInPod(ctx context.Context, ns, pod, container string, cmd []string) (string, error) {
	if !isLook(cmd) {
		return h.KubeClient.ExecInPod(ctx, ns, pod, container, cmd)
	}
	h.looks++
	end, ok := ctx.Deadline()
	if !ok {
		return "", errors.New("no deadline")
	}
	h.left = time.Until(end)
	return "", context.DeadlineExceeded
}

// A look that never returns is cut off with the database's own sample, so the next database is still asked.
func TestAHangingLookCostsOnlyItsOwnDatabase(t *testing.T) {
	for name, lab := range map[string]fullLab{"Postgres": postgresFull(t, false, says("")), "MySQL": mysqlFull(t, says(""))} {
		h := &hangingLook{KubeClient: lab.svc.k8sClient}
		lab.svc.k8sClient = h
		open := lab.minutes(3)
		if h.looks < 3 || h.left <= 0 || h.left > sampleTimeout || len(open) != 0 {
			t.Fatalf("%s: looks %d, time left %v, open %v", name, h.looks, h.left, open)
		}
	}
}

// moving answers every look with other unsigned connections: logins that come and go.
func moving(answer func(first int) string) func(string) (string, error) {
	first := 100
	return func(string) (string, error) {
		first += 1000
		return answer(first), nil
	}
}

// A far application's logins are unsigned for a moment each, so the same ones are not there a moment later.
func TestALoginStillOnItsWayIsNotAStranger(t *testing.T) {
	labs := map[string]fullLab{
		"Postgres":   postgresFull(t, false, moving(func(first int) string { return refusedFrom(first, 8, 20, 32) })),
		"DocumentDB": postgresFull(t, true, moving(func(first int) string { return refusedFrom(first, 8, 0, 52) })),
		"MySQL":      mysqlFull(t, moving(func(first int) string { return mysqlAnswer(first, 101, 70, 100) })),
	}
	for name, lab := range labs {
		t.Run(name, func(t *testing.T) {
			if open := lab.minutes(3); open[strangersMetric] || !open[connectionsMetric] {
				t.Fatalf("open = %v, want today's connections alert only", open)
			}
		})
	}
}

// A full database is told even when the second look says nothing; who fills it is then not claimed.
func TestAFullDatabaseWhoseSecondLookFailsIsOnlyFull(t *testing.T) {
	looks := 0
	lab := postgresFull(t, false, func(string) (string, error) {
		if looks++; looks%2 == 0 {
			return "", errors.New("the pod went away")
		}
		return refusedLook(0, 250, 0), nil
	})
	if open := lab.minutes(3); open[strangersMetric] || !open[connectionsMetric] {
		t.Fatalf("open = %v, want today's connections alert only", open)
	}
}

// The wait between the two looks ends with the database's own sample.
func TestTheSecondLookDoesNotOutliveItsSample(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	first, err := ParsePostgresLook(refusedLook(0, 250, 0))
	if err != nil {
		t.Fatal(err)
	}
	asked := false
	got := ConfirmStrangers(ctx, first, time.Hour, func() (FullLook, error) { asked = true; return first, nil })
	if asked || got.strangers() {
		t.Fatalf("asked %v, got %+v", asked, got)
	}
}

func TestTheStrangersWarningEndsWhenTheAttackEnds(t *testing.T) {
	answer := refusedLook(0, 250, 0)
	lab := postgresFull(t, false, func(string) (string, error) { return answer, nil })
	if !lab.minutes(3)[strangersMetric] {
		t.Fatal("not raised")
	}
	answer = "answered 3 60"
	if open := lab.minutes(3); len(open) != 0 {
		t.Fatalf("open = %v after the database is free again", open)
	}
}

func TestAFullSingleHostReachesTheAlert(t *testing.T) {
	svc, _ := singleHostMetrics(t, SingleHostFigures{Running: true, Full: &FullLook{Refused: true, Unsigned: 250, Max: 60}}, nil)
	metrics := svc.collectSingleHostMetrics(context.Background(), &domain.DatabaseInstance{ProjectID: "s-db"}, &domain.DatabaseMetrics{MetricsAvailable: true})
	alerts := NewAlertingService(t.TempDir())
	for i := 0; i < 3; i++ {
		alerts.CheckMetrics(metrics)
	}
	if open := openProjectMetrics(alerts, metrics.ProjectID); len(open) != 1 {
		t.Fatalf("open = %v, want one alert", open)
	}
}

// A server drops silent connections after a while, and others take their places: one reading between two such
// waves cannot be sure. It neither closes an open warning nor counts towards a new one.
func TestOneUnsureReadingDoesNotCloseTheStrangersWarning(t *testing.T) {
	wave, replaced := 100, false
	lab := postgresFull(t, false, func(string) (string, error) {
		if replaced {
			wave += 1000
		}
		return refusedFrom(wave, 0, 60, 0), nil
	})
	if !lab.minutes(3)[strangersMetric] {
		t.Fatal("not raised")
	}
	replaced = true
	if open := lab.minutes(1); !open[strangersMetric] {
		t.Fatalf("open = %v, the warning closed while the database is still full", open)
	}
}

func TestAnUnsureReadingStartsTheCountAgain(t *testing.T) {
	looks := 0
	lab := postgresFull(t, false, func(string) (string, error) {
		looks++
		if looks == 6 { // the second look of the third minute
			return refusedFrom(9000, 0, 60, 0), nil
		}
		return refusedLook(0, 60, 0), nil
	})
	if open := lab.minutes(5); open[strangersMetric] {
		t.Fatalf("open = %v after two, one unsure, two", open)
	}
	if open := lab.minutes(1); !open[strangersMetric] {
		t.Fatalf("open = %v, want the strangers' alert after three in a row", open)
	}
}

// MySQL drops a silent connection after a while, so a whole wave can be replaced between two looks. The
// next pair of looks finds the strangers there again.
func TestAWaveOfStrangersBetweenTwoLooksIsStillStrangers(t *testing.T) {
	looks := 0
	lab := mysqlFull(t, func(string) (string, error) {
		looks++
		wave := (looks + 2) / 3 * 1000 // three looks a minute
		if looks%3 == 1 {
			return mysqlAnswer(wave, 101, 99, 100), nil
		}
		return mysqlAnswer(wave+500, 101, 99, 100), nil
	})
	if open := lab.minutes(3); !open[strangersMetric] {
		t.Fatalf("open = %v, want the strangers' alert", open)
	}
}
