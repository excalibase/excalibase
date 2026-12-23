package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/logdrain"
)

// pgauditRecord is a pgaudit record as CloudNativePG prints it: the shape of the sample in its logging
// documentation (cloudnative-pg/cloudnative-pg docs/src/logging.md, "PGAudit Logs").
func pgauditRecord(user, pid, class, command, statement string) string {
	raw, _ := json.Marshal(map[string]any{"level": "info", "ts": 1627394507.8814096, "logger": "pgaudit",
		"msg": "record", "logging_pod": "proj-a-postgres-1", "record": map[string]any{
			"log_time": "2026-12-22 10:00:00.000 UTC", "user_name": user, "database_name": "app", "process_id": pid,
			"connection_from": "10.42.1.7:51000", "command_tag": command, "error_severity": "LOG",
			"sql_state_code": "00000", "backend_type": "client backend",
			"audit": map[string]string{"audit_type": "SESSION", "statement_id": "1", "substatement_id": "1",
				"class": class, "command": command, "statement": statement, "parameter": "<not logged>"},
		}})
	return string(raw)
}

func shownAudit(user, pid, class, command, statement string) string {
	return fmt.Sprintf("2026-12-22 10:00:00.000 UTC [%s] user=%s db=app LOG: AUDIT: SESSION,1,1,%s,%s,,,%s,<not logged>",
		pid, user, class, command, statement)
}

func auditLogsOf(t *testing.T, lines int, raw ...string) string {
	t.Helper()
	svc, _, mock := setupAuditTest(t)
	mock.PodLogs[testOpsDBNS+"/"+testOpsDBPostgres+"-1"] = strings.Join(raw, "\n") + "\n"
	logs, err := svc.GetAuditLogs(context.Background(), testOpsDB, lines)
	if err != nil {
		t.Fatalf("GetAuditLogs: %v", err)
	}
	return logs
}

func TestAuditTrailSaysWhoRanWhatAsPlainText(t *testing.T) {
	got := auditLogsOf(t, 100, pgauditRecord("app", "301", "READ", "SELECT", "select * from t"))
	want := shownAudit("app", "301", "READ", "SELECT", "select * from t") + "\n"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// pgaudit redacts CREATE and ALTER ROLE itself (pgaudit.c, TOKEN_REDACTED), not a password inside a block.
func TestAuditTrailMasksPasswords(t *testing.T) {
	for name, raw := range map[string]string{
		"alter role": pgauditRecord("app", "1", "ROLE", "ALTER ROLE", `ALTER ROLE reporting WITH PASSWORD 'S3cret-pw!'`),
		"do block": pgauditRecord("app", "1", "FUNCTION", "DO",
			`DO $$ BEGIN EXECUTE 'ALTER ROLE reporting PASSWORD ''S3cret-pw!'''; END $$`),
		// pgaudit's own message, errmsg("AUDIT: %s,...") with the statement quoted as CSV, left unparsed.
		"unparsed message": `{"level":"info","ts":"t","logger":"postgres","msg":"record","logging_pod":"p","record":{"log_time":"T UTC","process_id":"1","user_name":"app","error_severity":"LOG","message":"AUDIT: SESSION,1,1,ROLE,ALTER ROLE,,,\"ALTER ROLE reporting PASSWORD 'S3cret-pw!'\",<not logged>"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			got := auditLogsOf(t, 100, raw)
			if strings.Contains(got, "S3cret") || !strings.Contains(got, "ALTER ROLE reporting") || !strings.Contains(got, "'***'") {
				t.Fatalf("got %q", got)
			}
		})
	}
}

// The messages a PostgreSQL 17 with pgaudit logged for an ALTER ROLE and for the same one inside a block
// (ghcr.io/cloudnative-pg/postgresql:17), as CloudNativePG prints a message it left unparsed.
func TestAuditTrailKeepsNoPasswordOfRealPgauditMessages(t *testing.T) {
	record := func(message string) string {
		raw, _ := json.Marshal(map[string]any{"level": "info", "ts": "t", "logger": "pgaudit", "msg": "record", "logging_pod": "p",
			"record": map[string]string{"log_time": "T UTC", "process_id": "63", "error_severity": "LOG", "message": message}})
		return string(raw)
	}
	redacted := "AUDIT: SESSION,3,1,ROLE,ALTER ROLE,,,ALTER ROLE reporting WITH PASSWORD <REDACTED>,<not logged>"
	block := "AUDIT: SESSION,4,1,FUNCTION,DO,,,DO $$ BEGIN EXECUTE 'ALTER ROLE reporting PASSWORD ''S3cret-pw!'''; END $$,<not logged>"

	got := auditLogsOf(t, 100, record(redacted), record(block))

	lines := strings.Split(got, "\n")
	if strings.Contains(got, "S3cret") || lines[0] != "T UTC [63] LOG: "+redacted ||
		!strings.HasPrefix(lines[1], "T UTC [63] LOG: AUDIT: SESSION,4,1,FUNCTION,DO,,,DO $$") {
		t.Fatalf("got %q", got)
	}
}

// The platform's logins are left out, marked or not; a customer's login stays, marked or not.
func TestAuditTrailIsTheCustomersOnly(t *testing.T) {
	marked := "SELECT /* excalibase:platform */ 1"
	got := auditLogsOf(t, 0,
		pgauditRecord("postgres", "1", "ROLE", "ALTER ROLE", "ALTER ROLE app PASSWORD <REDACTED>"),
		pgauditRecord("postgres", "2", "READ", "SELECT", marked),
		pgauditRecord("cnpg_metrics_exporter", "3", "READ", "SELECT", "SELECT 1"),
		pgauditRecord("auth_admin", "4", "WRITE", "INSERT", "insert into auth.sessions values (1)"),
		pgauditRecord("app", "5", "READ", "SELECT", marked),
		pgauditRecord("excalibase_app", "6", "READ", "SELECT", "SELECT 2"),
	)
	want := shownAudit("app", "5", "READ", "SELECT", marked) + "\n" +
		shownAudit("excalibase_app", "6", "READ", "SELECT", "SELECT 2") + "\n"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestAuditTrailHidesInternals(t *testing.T) {
	got := auditLogsOf(t, 100, pgauditRecord("app", "1", "MISC", "SET",
		`SET application_name = 'proj-a-postgres-rw.org-proj-a.svc.cluster.local'`))
	for _, internal := range []string{"proj-a-postgres", "org-proj-a", "10.42.1.7", "logging_pod"} {
		if strings.Contains(got, internal) {
			t.Errorf("%q in %q", internal, got)
		}
	}
	if !strings.Contains(got, "SET application_name") {
		t.Errorf("got %q", got)
	}
}

// Platform records do not use up the lines asked for, and asking for no count leaves out none of the customer's.
func TestAuditTrailIsComplete(t *testing.T) {
	var raw []string
	for i := range 150 {
		raw = append(raw, pgauditRecord("app", strconv.Itoa(i), "READ", "SELECT", "SELECT 1"))
	}
	raw = append(raw, pgauditRecord("postgres", "900", "READ", "SELECT", "SELECT 1"))
	if got := strings.Count(auditLogsOf(t, 0, raw...), "\n"); got != 150 {
		t.Errorf("all: %d lines, want 150", got)
	}
	want := shownAudit("app", "148", "READ", "SELECT", "SELECT 1") + "\n" +
		shownAudit("app", "149", "READ", "SELECT", "SELECT 1") + "\n"
	if got := auditLogsOf(t, 2, raw...); got != want {
		t.Errorf("last two: %q", got)
	}
}

// MOCO's mysqld prints plain lines that name no login, so the marker says nothing about who ran them.
const (
	mysqlMarkedLine  = "2026-12-22T10:00:00.000000Z 9 [Note] Access: SELECT /* excalibase:platform */ 1"
	mysqlOrdinalLine = "2026-12-22T10:00:01.000000Z 9 [Note] ready for connections"
)

var markerByMode = []struct {
	mode  domain.DeploymentMode
	shown bool
}{{domain.ModeK8s, true}, {domain.ModeDocker, false}}

func TestLogsPageMarkerHidesMySQLLinesOnASingleHostOnly(t *testing.T) {
	for _, c := range markerByMode {
		t.Run(string(c.mode), func(t *testing.T) {
			svc, store, _ := setupOpsTest(t)
			project, err := store.FindByProjectID(testOpsDB)
			if err != nil {
				t.Fatal(err)
			}
			project.DBType, project.DeploymentMode = domain.MySQL, c.mode
			if err := store.Update(project); err != nil {
				t.Fatal(err)
			}
			server := lokiAnswering(t, mysqlMarkedLine, mysqlOrdinalLine)
			if c.mode == domain.ModeDocker {
				svc.SetHostLogStore(server.URL)
			} else {
				svc.SetLokiURL(server.URL)
			}
			got, err := svc.SearchLogs(context.Background(), testOpsDB, LogSearch{Lines: 10})
			if err != nil || !strings.Contains(got, "ready for connections") || strings.Contains(got, "Access: SELECT") != c.shown {
				t.Fatalf("got %q, %v; marked line shown = %v", got, err, c.shown)
			}
		})
	}
}

func TestLogDrainMarkerHidesMySQLLinesOnASingleHostOnly(t *testing.T) {
	for _, c := range markerByMode {
		t.Run(string(c.mode), func(t *testing.T) {
			f := newDrainFixture(t)
			if c.mode == domain.ModeDocker {
				f = newSingleHostDrainFixture(t)
			}
			f.instances["proj-m"] = &domain.DatabaseInstance{ProjectID: "proj-m", Namespace: "org-proj-m",
				DBType: domain.MySQL, DeploymentMode: c.mode}
			server := lokiAnswering(t, mysqlMarkedLine, mysqlOrdinalLine)
			f.svc.logs = NewLokiReader(server.URL, server.Client())
			f.datadog(t, "proj-m")
			f.now = time.Now().Add(time.Hour)
			batches, err := f.svc.Pull(context.Background(), 8)
			if err != nil || len(batches) != 1 {
				t.Fatalf("Pull = %d batches, %v", len(batches), err)
			}
			if got := joinLines(batches[0].Lines); !strings.Contains(got, "ready for connections") ||
				strings.Contains(got, "Access: SELECT") != c.shown {
				t.Fatalf("got %q; marked line shown = %v", got, c.shown)
			}
		})
	}
}

func joinLines(lines []logdrain.Line) string {
	var sb strings.Builder
	for _, line := range lines {
		sb.WriteString(line.Line + "\n")
	}
	return sb.String()
}
