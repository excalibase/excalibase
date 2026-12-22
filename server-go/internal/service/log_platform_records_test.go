package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// recordBy is an error record of a session of this role and backend type.
func recordBy(user, backend, message string) string {
	raw, _ := json.Marshal(map[string]any{"level": "info", "ts": "t", "logger": "postgres", "msg": "record", "logging_pod": "p",
		"record": map[string]string{"log_time": "T UTC", "process_id": "1", "user_name": user, "backend_type": backend,
			"error_severity": "ERROR", "message": message}})
	return string(raw)
}

func TestCustomerLogLineDropsThePlatformRolesRecords(t *testing.T) {
	for _, user := range []string{"postgres", "streaming_replica", "auth_admin", "cdc_watcher", "excalibase_scheduler",
		"documentdb", "excalibase_docbrowser", "cnpg_metrics_exporter", "held_restore_0123456789abcdef"} {
		if got, keep := customerLogLine(recordBy(user, "client backend", "boom")); keep {
			t.Errorf("%s: kept %q", user, got)
		}
	}
	// A read replica's login (replica_<id>) only ever replicates.
	if got, keep := customerLogLine(recordBy("replica_abc123", "walsender", "boom")); keep {
		t.Errorf("walsender: kept %q", got)
	}
}

// The customer's own errors stay, also of the logins the platform shares with them.
func TestCustomerLogLineKeepsTheCustomersRoles(t *testing.T) {
	for _, user := range []string{"", "app", "excalibase_app", "excalibase_runtime", "excalibase_reader",
		"excalibase_preview_1", "replica_abc123", "held_restore_mine", "Postgres_reports"} {
		want := "T UTC [1] ERROR: boom"
		if got, keep := customerLogLine(recordBy(user, "client backend", "boom")); !keep || got != want {
			t.Errorf("%q: got %q, %v", user, got, keep)
		}
	}
}

func TestCustomerLogLineDropsThePlatformsStatements(t *testing.T) {
	const marked = "SELECT /* excalibase:platform */ 1/0"
	record := func(fields map[string]any) string {
		fields["user_name"], fields["error_severity"] = "excalibase_app", "ERROR"
		raw, _ := json.Marshal(map[string]any{"level": "info", "ts": "t", "logger": "postgres", "msg": "record", "logging_pod": "p", "record": fields})
		return string(raw)
	}
	for name, form := range map[string]func(string) string{
		"failed statement": func(s string) string { return record(map[string]any{"message": "division by zero", "query": s}) },
		"logged statement": func(s string) string { return record(map[string]any{"message": "statement: " + s}) },
		"audit": func(s string) string {
			return record(map[string]any{"audit": map[string]string{"audit_type": "SESSION", "statement": s}})
		},
		"stderr in CNPG":      func(s string) string { return rawStderr("LOG:  statement: " + s) },
		"single host":         func(s string) string { return "2026-12-21 05:00:00 UTC [1] STATEMENT:  " + s },
		"single host, logged": func(s string) string { return "2026-12-21 05:00:00 UTC [1] LOG:  statement: " + s },
	} {
		if got, keep := customerLogLine(form(marked)); keep {
			t.Errorf("%s: kept %q", name, got)
		}
		if _, keep := customerLogLine(form("SELECT 1/0")); !keep {
			t.Errorf("%s: dropped the customer's statement", name)
		}
	}
}

func TestCustomerLogLinesNeverNameTheReplicationRole(t *testing.T) {
	raw := recordBy("app", "client backend", `role "streaming_replica" is reserved`) + "\n" +
		`LOG:  connection authorized: user=streaming_replica` + "\n"
	want := "T UTC [1] ERROR: role \"[platform role]\" is reserved\nLOG:  connection authorized: user=[platform role]\n"
	if got := publicLogLines(raw, LogSearch{Lines: 10}, false); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// The gateway container runs no PostgreSQL: what it prints is the platform's, so no project reads it.
func TestDocumentDBLogsAreTheDatabaseContainersOnly(t *testing.T) {
	inst := &domain.DatabaseInstance{ProjectID: "p1", Namespace: "n", DBType: domain.PostgreSQL,
		DocumentDB: true, Infra: domain.NewInfraNames("p1")}
	want := `{namespace="n",cnpg_io_cluster="p1-postgres",container="postgres"}`
	for _, selector := range []func(*domain.DatabaseInstance) string{databaseLogSelector, drainLogSelector} {
		if got := selector(inst); got != want {
			t.Errorf("selector = %s", got)
		}
	}

	svc, store, mock := setupOpsTest(t)
	project, err := store.FindByProjectID(testOpsDB)
	if err != nil {
		t.Fatal(err)
	}
	project.DocumentDB = true
	if err := store.Update(project); err != nil {
		t.Fatal(err)
	}
	pod := testOpsDBNS + "/" + testOpsDB + "-postgres-1"
	mock.PodLogs[pod+"/postgres"] = "LOG:  ready\n"
	mock.PodLogs[pod+"/documentdb-gateway"] = "gateway listening\n"
	got, err := svc.SearchLogs(context.Background(), testOpsDB, LogSearch{Lines: 10})
	if err != nil || got != "LOG:  ready\n" {
		t.Fatalf("got %q, %v", got, err)
	}
}

// Each pod is a Loki stream: the lines kept are the newest of all, newest first.
func TestLogsPageOrdersTheLinesOfAllStreams(t *testing.T) {
	stream := func(values ...[]string) map[string]any { return map[string]any{"values": values} }
	at := func(n int, line string) []string {
		return []string{strconv.FormatInt(time.Now().Add(-time.Hour).Unix()+int64(n), 10) + "000000000", line}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"result": []any{
			stream(at(3, "p3"), at(1, "p1")), stream(at(4, "r4"), at(2, "r2")),
		}}})
	}))
	defer server.Close()
	svc, _, _ := setupOpsTest(t)
	svc.SetLokiURL(server.URL)
	got, err := svc.SearchLogs(context.Background(), testOpsDB, LogSearch{Lines: 3})
	if err != nil || strings.TrimSpace(got) != "r4\np3\nr2" {
		t.Fatalf("got %q, %v", got, err)
	}
}
