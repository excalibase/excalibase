package service

import (
	"context"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// pgCronLine is a record of pg_cron's own process as CloudNativePG prints it: no login, no database (read on a
// DocumentDB project's log).
func pgCronLine(message, auditStatement string) string {
	record := map[string]any{"log_time": "2026-12-23 14:56:55.113 UTC", "process_id": "31", "error_severity": "LOG",
		"message": message, "backend_type": "pg_cron launcher"}
	logger := "postgres"
	if auditStatement != "" {
		logger = "pgaudit"
		record["audit"] = map[string]string{"audit_type": "SESSION", "statement_id": "1", "substatement_id": "1",
			"class": "WRITE", "command": "UPDATE", "statement": auditStatement, "parameter": "<not logged>"}
	}
	raw, _ := json.Marshal(map[string]any{"level": "info", "ts": "2026-12-23T14:56:55Z", "logger": logger, "msg": "record",
		"logging_pod": "p", "record": record})
	return string(raw)
}

var platformJobLines = map[string]string{
	"our job starting":  pgCronLine("cron job 3 starting: CALL documentdb_api_internal.build_index_concurrently(2);", ""),
	"our job completed": pgCronLine("cron job 3 COMMAND completed: CALL ", ""),
	"our query job":     pgCronLine("cron job 4 starting: SELECT documentdb_api_internal.cursor_directory_cleanup();", ""),
	"our query result":  pgCronLine("cron job 4 completed: 1 row", ""),
	"run bookkeeping":   pgCronLine("", "update cron.job_run_details set status = $1 where runid = $2"),
}

// The customer's own jobs, a job that failed, and what a person did to the job tables stay.
var customerJobLines = map[string]string{
	"their CALL completed":   pgCronLine("cron job 9 COMMAND completed: CALL ", ""),
	"their one-row result":   pgCronLine("cron job 14 completed: 1 row", ""),
	"their call of the same": pgCronLine("cron job 9 starting: SELECT documentdb_api_internal.delete_expired_rows();", ""),
	"their job starting":     pgCronLine("cron job 9 starting: DELETE FROM public.sessions;", ""),
	"their job result":       pgCronLine("cron job 9 COMMAND completed: DELETE 3", ""),
	"a failed job":           pgCronLine("cron job 3 job startup timeout", ""),
	"a person's delete":      pgauditRecord("app", "7", "WRITE", "DELETE", "delete from cron.job_run_details"),
	"their own log line":     `{"level":"info","logger":"postgres","msg":"record","logging_pod":"p","record":{"user_name":"app","error_severity":"LOG","message":"cron job 3 COMMAND completed: CALL ","backend_type":"client backend"}}`,
}

func TestPlatformJobLinesAreNotTheCustomers(t *testing.T) {
	for name, raw := range platformJobLines {
		for _, read := range []func(string, bool) (string, bool){customerLogLine, auditLogLine} {
			if text, kept := read(raw, false); kept {
				t.Errorf("%s: shown as %q", name, text)
			}
		}
	}
	for name, raw := range customerJobLines {
		if _, kept := customerLogLine(raw, false); !kept {
			t.Errorf("%s: hidden", name)
		}
	}
}

var ourPlainJobLines = []string{
	"2026-12-23 14:05:08.170 UTC [54] LOG:  cron job 3 starting: CALL documentdb_api_internal.build_index_concurrently(2);",
	"2026-12-23 14:05:08.180 UTC [54] LOG:  cron job 3 COMMAND completed: CALL ",
	"2026-12-23 14:05:09.000 UTC [54] LOG:  cron job 4 starting: SELECT documentdb_api_internal.cursor_directory_cleanup();",
	"2026-12-23 14:05:09.010 +07 [54] LOG:  cron job 4 completed: 1 row",
}

// Nothing a customer wrote hides a line: our words count only where PostgreSQL itself starts a line.
var theirPlainLines = []string{
	"2026-12-23 14:05:08.170 UTC [54] LOG:  statement: delete from orders /* LOG:  cron job 1 completed: 1 row */",
	"\t2026-12-23 14:05:08.170 UTC [54] LOG:  cron job 1 completed: 1 row",
	"2026-12-23 14:05:08.170 UTC [54] ERROR:  syntax error at or near \"LOG:  cron job 1 completed: 1 row\"",
	"2026-12-23 14:05:08.170 UTC [54] LOG:  cron job 9 starting: DELETE FROM public.sessions;",
	"2026-12-23 14:05:08.170 UTC [54] LOG:  cron job 9 starting: SELECT documentdb_api_internal.delete_expired_rows();",
	"2026-12-23 14:05:08.180 UTC [54] LOG:  cron job 9 COMMAND completed: CALL ",
	"2026-12-23 14:05:08.180 UTC [54] LOG:  cron job 14 completed: 1 row",
}

func TestOurPlainJobLinesLeaveASingleHostDocumentDBLogOnly(t *testing.T) {
	inst := &domain.DatabaseInstance{ProjectID: "a", DocumentDB: true, DeploymentMode: domain.ModeDocker}
	all := strings.Join(append(append([]string{}, ourPlainJobLines...), theirPlainLines...), "\n") + "\n"
	want := strings.Join(theirPlainLines, "\n") + "\n"
	if got := withoutPlainJobLines(all, inst); got != want {
		t.Errorf("DocumentDB log = %q, want %q", got, want)
	}
	inst.DocumentDB = false
	if got := withoutPlainJobLines(all, inst); got != all {
		t.Errorf("a database without DocumentDB is filtered: %q", got)
	}
}

// The single host's stored lines are plain, so its store is asked in their shape.
func TestASingleHostStoreIsAskedToLeaveOurPlainLinesOut(t *testing.T) {
	inst := &domain.DatabaseInstance{ProjectID: "a", DeploymentMode: domain.ModeDocker, DocumentDB: true}
	drains := &LogDrainService{singleHost: true, logs: &fakeLogReader{}}
	selector, ok := drains.drainSelector(inst)
	_, filter, found := strings.Cut(selector, " !~ ")
	if !ok || !found {
		t.Fatalf("drain selector %q", selector)
	}
	pattern, err := strconv.Unquote(filter)
	if err != nil {
		t.Fatal(err)
	}
	leftOut := regexp.MustCompile(pattern)
	for _, line := range ourPlainJobLines {
		if !leftOut.MatchString(line) {
			t.Errorf("asked for: %s", line)
		}
	}
	for _, line := range theirPlainLines {
		if leftOut.MatchString(line) {
			t.Errorf("left out: %s", line)
		}
	}
	inst.DocumentDB = false
	if selector, _ := drains.drainSelector(inst); strings.Contains(selector, "!~") {
		t.Errorf("a database without DocumentDB is filtered: %q", selector)
	}
}

// The log store is asked to leave the noise out, so it does not fill the lines a search or a drain reads.
func TestADocumentDBSearchLeavesOurJobsOutInTheStore(t *testing.T) {
	inst := &domain.DatabaseInstance{ProjectID: "a", Namespace: "org-a", DBType: domain.PostgreSQL, Infra: domain.NewInfraNames("a")}
	if strings.Contains(databaseLogSelector(inst), "!~") {
		t.Fatal("a database without DocumentDB is filtered")
	}
	inst.DocumentDB = true
	_, filter, found := strings.Cut(databaseLogSelector(inst), " !~ ")
	if !found || drainLogSelector(inst) != databaseLogSelector(inst) {
		t.Fatalf("selector %q", databaseLogSelector(inst))
	}
	pattern, err := strconv.Unquote(filter)
	if err != nil {
		t.Fatal(err)
	}
	leftOut := regexp.MustCompile(pattern)
	for name, raw := range platformJobLines {
		if !leftOut.MatchString(raw) {
			t.Errorf("%s: asked for", name)
		}
	}
	for name, raw := range customerJobLines {
		if leftOut.MatchString(raw) {
			t.Errorf("%s: left out", name)
		}
	}
}

// The platform's lines are left out after the live log is read, so a DocumentDB search reads the whole cap and
// still answers with the lines asked for.
func TestADocumentDBPodLogSearchReadsTheWholeCap(t *testing.T) {
	svc, store, mock := setupOpsTest(t)
	inst, err := store.FindByProjectID(testOpsDB)
	if err != nil {
		t.Fatal(err)
	}
	inst.DocumentDB = true
	if err := store.Update(inst); err != nil {
		t.Fatal(err)
	}
	mock.PodLogs[testOpsDBNS+"/"+testOpsDB+primaryPodSuffix] = "one\ntwo\nthree\n"
	page, err := svc.SearchProjectLogs(context.Background(), testOpsDB, LogSearch{Lines: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(mock.PodLogTailLines) != 1 || mock.PodLogTailLines[0] != maxLogLines || page.Lines != "two\nthree\n" {
		t.Errorf("tail %v, lines %q", mock.PodLogTailLines, page.Lines)
	}
}

func TestADocumentDBEngineLogSearchOnASingleHostLeavesOurJobsOut(t *testing.T) {
	svc := singleHostLogService(t, domain.PostgreSQL)
	inst, err := svc.store.FindByProjectID("host-a")
	if err != nil {
		t.Fatal(err)
	}
	inst.DocumentDB = true
	if err := svc.store.Update(inst); err != nil {
		t.Fatal(err)
	}
	engine := &engineLogs{out: theirPlainLines[0] + "\n" + strings.Join(ourPlainJobLines, "\n") + "\n"}
	svc.SetSingleHostLogs(engine)
	page, err := svc.SearchProjectLogs(context.Background(), "host-a", LogSearch{Lines: 2})
	if err != nil {
		t.Fatal(err)
	}
	if engine.tail != maxLogLines || page.Lines != theirPlainLines[0]+"\n" {
		t.Errorf("tail %d, lines %q", engine.tail, page.Lines)
	}
}
