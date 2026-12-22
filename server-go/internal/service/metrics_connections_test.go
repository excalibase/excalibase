package service

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const exporterHead = "HTTP/1.0 200 OK\r\nContent-Type: text/plain\r\n\r\n"

func primaryKey() string {
	return "org-m-db/" + domain.NewInfraNames("m-db").PostgresPrimaryPod()
}

// EXC-1144 (G3): a database with no free connection cannot be asked how many it has. The page used to
// read "0 of —" then; the figures are now null with a reason, never a calm zero.
func TestAnExporterThatCannotConnectGivesUnavailableNotZero(t *testing.T) {
	bodies := map[string]string{
		"collector down": `cnpg_collector_up{cluster="m-db-postgres"} 0
cnpg_collector_last_collection_error 1
cnpg_backends_total{state="active",datname="app"} 0
`,
		"no backends series": `cnpg_collector_up{cluster="m-db-postgres"} 1
cnpg_collector_last_available_backup_timestamp 1711929600
`,
	}
	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			svc, mock := setupMetricsCollectTest(t)
			mock.ExecOutput[primaryKey()] = exporterHead + body
			m, err := svc.GetCurrentMetrics(context.Background(), "m-db")
			if err != nil {
				t.Fatal(err)
			}
			assertConnectionsUnavailable(t, m)
		})
	}
}

func assertConnectionsUnavailable(t *testing.T, m *domain.DatabaseMetrics) {
	t.Helper()
	if m.ActiveConnections != nil || m.IdleConnections != nil || m.ConnectionsUsedPercent != nil {
		t.Fatalf("connections = %v idle %v used %v, want null", m.ActiveConnections, m.IdleConnections, m.ConnectionsUsedPercent)
	}
	if m.ConnectionsUnavailableReason == nil || *m.ConnectionsUnavailableReason == "" {
		t.Fatal("no reason for the missing connection figures")
	}
	reason := strings.ToLower(*m.ConnectionsUnavailableReason)
	for _, internal := range []string{"cnpg", "exec", "postgres-1", "9187", "org-m-db"} {
		if strings.Contains(reason, internal) {
			t.Errorf("reason %q names %q", reason, internal)
		}
	}
}

// The control: the same read that works gives the figures and no reason.
func TestAnExporterThatAnswersGivesTheFiguresAndAShare(t *testing.T) {
	svc, mock := setupMetricsCollectTest(t)
	mock.ExecOutput[primaryKey()] = exporterHead + `cnpg_collector_up{cluster="m-db-postgres"} 1
cnpg_backends_total{state="active",datname="app"} 30
cnpg_backends_total{state="idle",datname="app"} 24
cnpg_pg_settings_setting{name="max_connections"} 60
`
	m, err := svc.GetCurrentMetrics(context.Background(), "m-db")
	if err != nil {
		t.Fatal(err)
	}
	if m.ActiveConnections == nil || *m.ActiveConnections != 54 || m.ConnectionsUnavailableReason != nil {
		t.Fatalf("connections = %v reason %v, want 54 and none", m.ActiveConnections, m.ConnectionsUnavailableReason)
	}
	if m.ConnectionsUsedPercent == nil || *m.ConnectionsUsedPercent != 90 {
		t.Fatalf("used = %v, want 90", m.ConnectionsUsedPercent)
	}
}

// A database that has no limit figure has no share: never a guessed 100.
func TestNoConnectionLimitMeansNoShare(t *testing.T) {
	svc, mock := setupMetricsCollectTest(t)
	mock.ExecOutput[primaryKey()] = exporterHead + `cnpg_backends_total{state="active",datname="app"} 30
`
	m, _ := svc.GetCurrentMetrics(context.Background(), "m-db")
	if m.ActiveConnections == nil || m.ConnectionsUsedPercent != nil {
		t.Fatalf("active %v used %v, want the count and no share", m.ActiveConnections, m.ConnectionsUsedPercent)
	}
}

// With copies, each copy has its own sessions against the same limit: the share is the busiest copy's,
// not the sum over copies (three copies at 40 of 100 are not 120%).
func TestTheShareIsTheBusiestCopyNotTheSum(t *testing.T) {
	svc, mock := setupMetricsCollectTest(t)
	names := domain.NewInfraNames("m-db")
	mock.SetupPostgreSQLMock("m-db", "org-m-db", 3)
	body := func(n int) string {
		return exporterHead + "cnpg_backends_total{state=\"idle\",datname=\"app\"} " + strconv.Itoa(n) + "\ncnpg_pg_settings_setting{name=\"max_connections\"} 100\n"
	}
	mock.ExecOutput["org-m-db/"+names.PostgresPod(1)] = body(40)
	mock.ExecOutput["org-m-db/"+names.PostgresPod(2)] = body(40)
	mock.ExecOutput["org-m-db/"+names.PostgresPod(3)] = body(55)
	inst, _ := svc.store.FindByProjectID("m-db")
	inst.Tier = domain.Standard
	if err := svc.store.Update(inst); err != nil {
		t.Fatal(err)
	}
	m, err := svc.GetCurrentMetrics(context.Background(), "m-db")
	if err != nil {
		t.Fatal(err)
	}
	if m.ConnectionsUsedPercent == nil || *m.ConnectionsUsedPercent != 55 {
		t.Fatalf("used = %v, want the busiest copy's 55", *m.ConnectionsUsedPercent)
	}
}
