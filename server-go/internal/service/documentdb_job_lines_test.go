package service

import (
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
	"our query job":     pgCronLine("cron job 4 starting: SELECT documentdb_api_internal.delete_expired_rows();", ""),
	"our query result":  pgCronLine("cron job 4 completed: 1 row", ""),
	"run bookkeeping":   pgCronLine("", "update cron.job_run_details set status = $1 where runid = $2"),
}

// The customer's own jobs, a job that failed, and what a person did to the job tables stay.
var customerJobLines = map[string]string{
	"their job starting": pgCronLine("cron job 9 starting: DELETE FROM public.sessions;", ""),
	"their job result":   pgCronLine("cron job 9 COMMAND completed: DELETE 3", ""),
	"a failed job":       pgCronLine("cron job 3 job startup timeout", ""),
	"a person's delete":  pgauditRecord("app", "7", "WRITE", "DELETE", "delete from cron.job_run_details"),
	"their own log line": `{"level":"info","logger":"postgres","msg":"record","logging_pod":"p","record":{"user_name":"app","error_severity":"LOG","message":"cron job 3 COMMAND completed: CALL ","backend_type":"client backend"}}`,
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

// A single host's log is plain lines with no login.
func TestPlatformJobLinesAreHiddenOnASingleHost(t *testing.T) {
	ours := []string{
		"2026-12-23 14:05:08.170 UTC [54] LOG:  cron job 3 starting: CALL documentdb_api_internal.build_index_concurrently(2);",
		"2026-12-23 14:05:08.180 UTC [54] LOG:  cron job 3 COMMAND completed: CALL ",
		"2026-12-23 14:05:08.181 UTC [54] LOG:  AUDIT: SESSION,141,1,WRITE,INSERT,,,\"insert into cron.job_run_details (jobid, runid) values ($1,$2)\",<not logged>",
	}
	for _, line := range ours {
		if _, kept := customerLogLine(line, true); kept {
			t.Errorf("shown: %s", line)
		}
	}
	theirs := "2026-12-23 14:05:08.170 UTC [54] LOG:  cron job 9 starting: DELETE FROM public.sessions;"
	if _, kept := customerLogLine(theirs, true); !kept {
		t.Error("a customer's job is hidden")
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
