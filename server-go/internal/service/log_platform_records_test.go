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
		if got, keep := customerLogLine(recordBy(user, "client backend", "boom"), false); keep {
			t.Errorf("%s: kept %q", user, got)
		}
	}
	// A read replica's login (replica_<id>) only ever replicates.
	if got, keep := customerLogLine(recordBy("replica_abc123", "walsender", "boom"), false); keep {
		t.Errorf("walsender: kept %q", got)
	}
}

// The customer's own errors stay, also of the logins the platform shares with them.
func TestCustomerLogLineKeepsTheCustomersRoles(t *testing.T) {
	for _, user := range []string{"", "app", "excalibase_app", "excalibase_runtime", "excalibase_reader",
		"excalibase_preview_1", "replica_abc123", "held_restore_mine", "Postgres_reports"} {
		want := "T UTC [1] ERROR: boom"
		if got, keep := customerLogLine(recordBy(user, "client backend", "boom"), false); !keep || got != want {
			t.Errorf("%q: got %q, %v", user, got, keep)
		}
	}
}

const markedStatement = "SELECT /* excalibase:platform */ 1/0"

// markedForms is a marked statement in each shape a Kubernetes database's log carries it, of a session of user.
func markedForms(user string) map[string]string {
	record := func(logger string, fields map[string]any) string {
		fields["user_name"], fields["error_severity"], fields["backend_type"] = user, "ERROR", "client backend"
		raw, _ := json.Marshal(map[string]any{"level": "info", "ts": "t", "logger": logger, "msg": "record", "logging_pod": "p", "record": fields})
		return string(raw)
	}
	audit := map[string]any{"audit": map[string]string{"audit_type": "SESSION", "statement": markedStatement}}
	failed := record("postgres", map[string]any{"message": "division by zero", "query": markedStatement})
	return map[string]string{
		"failed statement":    failed,
		"logged statement":    record("postgres", map[string]any{"message": "statement: " + markedStatement}),
		"audit":               record("pgaudit", audit),
		"record cut mid-line": failed[:strings.Index(failed, markedStatement)+len(markedStatement)],
	}
}

// A customer cannot hide their own activity by writing the platform's marker into it.
func TestCustomerLogLineKeepsTheCustomersMarkedStatements(t *testing.T) {
	for _, user := range []string{"app", "excalibase_app"} {
		for name, raw := range markedForms(user) {
			if got, keep := customerLogLine(raw, false); !keep || !strings.Contains(got, "excalibase:platform") {
				t.Errorf("%s, %s: got %q, %v", user, name, got, keep)
			}
		}
	}
	// PostgreSQL's own stderr line names no login.
	if _, keep := customerLogLine(rawStderr("LOG:  statement: "+markedStatement), false); !keep {
		t.Error("stderr in CNPG: dropped")
	}
}

func TestCustomerLogLineDropsThePlatformLoginsMarkedStatements(t *testing.T) {
	for name, raw := range markedForms("postgres") {
		// A cut line names no login that can be read.
		if name == "record cut mid-line" {
			continue
		}
		if got, keep := customerLogLine(raw, false); keep {
			t.Errorf("%s: kept %q", name, got)
		}
	}
}

// A single host's plain lines name no login, and its operator is the customer: the marker tells them apart.
func TestCustomerLogLineDropsMarkedSingleHostLines(t *testing.T) {
	for _, prefix := range []string{"2026-12-21 05:00:00 UTC [1] STATEMENT:  ", "2026-12-21 05:00:00 UTC [1] LOG:  statement: "} {
		if got, keep := customerLogLine(prefix+markedStatement, true); keep {
			t.Errorf("kept %q", got)
		}
		if _, keep := customerLogLine(prefix+"SELECT 1/0", true); !keep {
			t.Errorf("%q: dropped the customer's statement", prefix)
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
		// The platform's own job lines are then left out of what the container printed (EXC-1192).
		if got := selector(inst); got != withoutPlatformJobs(want, inst) || !strings.HasPrefix(got, want) {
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
