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
	"github.com/excalibase/provisioning-poc/internal/logdrain"
)

// The shapes CloudNativePG's postgres container prints, as read from a running cluster.
const (
	sampleWarning = `{"level":"info","ts":"2026-12-21T05:03:37.817855861Z","logger":"postgres","msg":"record","logging_pod":"proj-a-postgres-1","record":{"log_time":"2026-12-21 05:03:37.817 UTC","user_name":"app","database_name":"app","process_id":"196","connection_from":"[local]","command_tag":"REVOKE ROLE","error_severity":"WARNING","sql_state_code":"01000","message":"role \"a\" has not been granted membership in role \"b\"","backend_type":"client backend"}}`
	sampleError   = `{"level":"info","ts":"2026-12-21T05:04:00Z","logger":"postgres","msg":"record","logging_pod":"proj-a-postgres-1","record":{"log_time":"2026-12-21 05:04:00.100 UTC","process_id":"197","connection_from":"10.42.1.7:51000","error_severity":"ERROR","message":"duplicate key value violates unique constraint \"t_pkey\"","detail":"Key (id)=(1)\nalready exists.","hint":"Use another id.","query":"insert into t values (1)"}}`
	sampleAudit   = `{"level":"info","ts":"2026-12-21T05:05:00Z","logger":"pgaudit","msg":"record","logging_pod":"proj-a-postgres-1","record":{"log_time":"2026-12-21 05:05:00.200 UTC","process_id":"198","error_severity":"LOG","message":"","audit":{"audit_type":"SESSION","statement_id":"1","substatement_id":"1","class":"READ","command":"SELECT","object_type":"TABLE","object_name":"public.t","statement":"select * from t","parameter":"<none>"}}}`
	sampleManager = `{"level":"info","ts":"2026-12-21T05:06:00Z","logger":"wal-archive","msg":"Archived WAL file","logging_pod":"proj-a-postgres-1","walName":"000000010000000000000001"}`
	sampleData    = `{"level":"info","ts":"2026-12-21T05:06:01Z","logger":"pg_controldata","msg":"pg_control version number:            1700\n","pipe":"stdout","logging_pod":"proj-a-postgres-1"}`
	sampleBackup  = `{"level":"info","ts":"2026-12-21T05:06:02Z","msg":"Backup completed","backupName":"b1","logging_pod":"proj-a-postgres-1"}`
	sampleStderr  = `{"level":"info","ts":"2026-12-21T05:03:33Z","logger":"postgres","msg":"2026-12-21 05:03:33.795 UTC [21] LOG:  ending log output to stderr","source":"/controller/log/postgres","logging_pod":"proj-a-postgres-1"}`

	unwrappedWarning = `2026-12-21 05:03:37.817 UTC [196] WARNING: role "a" has not been granted membership in role "b"`
	unwrappedError   = `2026-12-21 05:04:00.100 UTC [197] ERROR: duplicate key value violates unique constraint "t_pkey" DETAIL: Key (id)=(1) already exists. HINT: Use another id. STATEMENT: insert into t values (1)`
	unwrappedAudit   = `2026-12-21 05:05:00.200 UTC [198] LOG: AUDIT: SESSION,1,1,READ,SELECT,TABLE,public.t,select * from t,<none>`
)

func TestPostgresLogSelectorNamesTheContainer(t *testing.T) {
	got := postgresLogSelector("org-proj-a", domain.NewInfraNames("proj-a"))
	want := `{namespace="org-proj-a",cnpg_io_cluster="proj-a-postgres",container="postgres"}`
	if got != want {
		t.Fatalf("selector = %s, want %s", got, want)
	}
}

func TestCustomerLogLineUnwrapsPostgresRecords(t *testing.T) {
	for name, c := range map[string]struct{ raw, want string }{
		"record":                  {sampleWarning, unwrappedWarning},
		"detail and hint":         {sampleError, unwrappedError},
		"pgaudit":                 {sampleAudit, unwrappedAudit},
		"pgaudit left unparsed":   {`{"level":"info","ts":"t","logger":"pgaudit","msg":"record","record":{"log_time":"T UTC","process_id":"1","error_severity":"LOG","message":"AUDIT: x","audit":{}}}`, "T UTC [1] LOG: AUDIT: x"},
		"plain line":              {"2026-12-21 05:03:33.795 UTC [21] LOG:  checkpoint complete", "2026-12-21 05:03:33.795 UTC [21] LOG:  checkpoint complete"},
		"malformed brace":         {`{"level":"info","ts":`, `{"level":"info","ts":`},
		"JSON that is not CNPG's": {`{"a": 1}`, `{"a": 1}`},
		"empty":                   {"", ""},
	} {
		t.Run(name, func(t *testing.T) {
			got, keep := customerLogLine(c.raw, false)
			if !keep || got != c.want {
				t.Fatalf("customerLogLine = %q, %v; want %q", got, keep, c.want)
			}
		})
	}
}

func TestCustomerLogLineDropsTheOperatorsLines(t *testing.T) {
	for name, raw := range map[string]string{
		"wal-archive":                          sampleManager,
		"pg_controldata":                       sampleData,
		"no logger":                            sampleBackup,
		"collector start-up, ending stderr":    sampleStderr,
		"collector start-up, redirecting":      rawStderr("2026-12-21 05:03:33.700 UTC [21] LOG:  redirecting log output to logging collector process"),
		"collector start-up hint, directory":   rawStderr(`2026-12-21 05:03:33.701 UTC [21] HINT:  Future log output will appear in directory "/controller/log".`),
		"collector start-up hint, csvlog":      rawStderr(`2026-12-21 05:03:33.796 UTC [21] HINT:  Future log output will go to log destination "csvlog".`),
		"raw line with no severity":            rawStderr("Instance is still down, will retry in 1 second"),
		"severity only quoted":                 rawStderr(`Refused "x [1] FATAL:  y"`),
		"raw severity from another logger":     `{"level":"info","ts":"t","logger":"instance-manager","msg":"LOG:  x","logging_pod":"p"}`,
		"another logger's record":              `{"level":"info","ts":"t","logger":"instance-manager","msg":"record","record":{"message":"x"}}`,
		"a postgres line that is not a record": `{"level":"info","ts":"t","logger":"postgres","msg":"Refreshed","record":{"message":"x"}}`,
		"record of nothing":                    `{"level":"info","ts":"t","logger":"postgres","msg":"record"}`,
	} {
		t.Run(name, func(t *testing.T) {
			if got, keep := customerLogLine(raw, false); keep {
				t.Fatalf("kept %q", got)
			}
		})
	}
}

// The object store is redacted from the unwrapped text (EXC-1072), where JSON escapes are gone.
func TestCustomerLogLineIsRedactedAfterUnwrapping(t *testing.T) {
	raw := `{"level":"info","ts":"t","logger":"postgres","msg":"record","record":{"log_time":"T UTC","process_id":"1","error_severity":"LOG","message":"to s3://bucket-x\u002fproj-a/wals"}}`
	got := publicLogLines(raw+"\n", LogSearch{Lines: 10}, false)
	if strings.Contains(got, "bucket-x") || !strings.HasPrefix(got, "T UTC [1] LOG: to ") {
		t.Fatalf("got %q", got)
	}
}

func TestSearchByTermMatchesTheUnwrappedText(t *testing.T) {
	raw := strings.Join([]string{sampleWarning, sampleManager, sampleError}, "\n") + "\n"
	for term, want := range map[string]string{
		"error: duplicate": unwrappedError + "\n",
		"Archived WAL":     "",
		"logging_pod":      "",
	} {
		if got := publicLogLines(raw, LogSearch{Lines: 10, Term: term}, false); got != want {
			t.Errorf("term %q found %q, want %q", term, got, want)
		}
	}
}

// Dropped lines do not count towards the lines asked for, and an answer of only dropped lines is empty.
func TestPublicLogLinesCutsAfterDropping(t *testing.T) {
	raw := strings.Join([]string{sampleWarning, sampleError, sampleManager, sampleBackup}, "\n") + "\n"
	if got := publicLogLines(raw, LogSearch{Lines: 2}, false); got != unwrappedWarning+"\n"+unwrappedError+"\n" {
		t.Errorf("got %q", got)
	}
	if got := publicLogLines(sampleManager+"\n"+sampleData+"\n", LogSearch{Lines: 10}, true); got != "" {
		t.Errorf("only dropped lines gave %q", got)
	}
}

func lokiAnswering(t *testing.T, lines ...string) *httptest.Server {
	t.Helper()
	values := make([][]string, len(lines))
	for i, line := range lines {
		values[i] = []string{strconv.FormatInt(drainNow.UnixNano()+int64(i+1), 10), line}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"result": []any{map[string]any{"values": values}}}})
	}))
	t.Cleanup(server.Close)
	return server
}

// drainThrough pulls proj-a's drain with the real reader over a Loki holding these lines.
func drainThrough(t *testing.T, lines ...string) (*drainFixture, *domain.LogDrain, []logdrain.Batch) {
	t.Helper()
	f := newDrainFixture(t)
	server := lokiAnswering(t, lines...)
	f.svc.logs = NewLokiReader(server.URL, server.Client())
	drain := f.datadog(t, "proj-a")
	f.now = drainNow.Add(time.Minute)
	return f, drain, f.pull(t)
}

func TestLogDrainSendsTheUnwrappedLines(t *testing.T) {
	_, _, batches := drainThrough(t, sampleWarning, sampleManager, sampleError)
	if len(batches) != 1 || len(batches[0].Lines) != 2 {
		t.Fatalf("batches = %+v", batches)
	}
	if batches[0].Lines[0].Line != unwrappedWarning || batches[0].Lines[1].Line != unwrappedError {
		t.Fatalf("lines = %+v", batches[0].Lines)
	}
}

// A full read is not the end of the range: the cursor stops at what was read, though some of it was dropped.
func TestLogDrainFullReadWithDroppedLinesKeepsTheRest(t *testing.T) {
	lines := make([]string, logdrain.MaxBatchLines)
	for i := range lines {
		lines[i] = sampleManager
	}
	lines[0] = sampleWarning
	_, _, batches := drainThrough(t, lines...)
	wantTo := drainNow.UnixNano() + int64(logdrain.MaxBatchLines) - 1
	if len(batches) != 1 || len(batches[0].Lines) != 1 || batches[0].To != wantTo {
		t.Fatalf("batches = %+v, want one line up to %d", batches, wantTo)
	}
}

func TestLogDrainFullReadOfDroppedLinesAdvancesOnlyThatFar(t *testing.T) {
	lines := make([]string, logdrain.MaxBatchLines)
	for i := range lines {
		lines[i] = sampleManager
	}
	f, drain, batches := drainThrough(t, lines...)
	if len(batches) != 0 {
		t.Fatalf("batches = %+v", batches)
	}
	stored, err := f.store.FindLogDrain(context.Background(), drain.ID)
	if err != nil {
		t.Fatal(err)
	}
	if want := drainNow.UnixNano() + int64(logdrain.MaxBatchLines) - 1; stored.CursorNS != want {
		t.Fatalf("cursor = %d, want %d", stored.CursorNS, want)
	}
}

func rawStderr(msg string) string {
	raw, _ := json.Marshal(map[string]string{"level": "info", "ts": "t", "logger": "postgres", "msg": msg, "logging_pod": "proj-a-postgres-1"})
	return string(raw)
}

// select 1/0: the customer reads which statement failed.
func TestCustomerLogLineShowsTheFailedStatement(t *testing.T) {
	raw := `{"level":"info","ts":"t","logger":"postgres","msg":"record","logging_pod":"p","record":{"log_time":"T UTC","process_id":"1","error_severity":"ERROR","message":"division by zero","query":"select\n1/0"}}`
	want := "T UTC [1] ERROR: division by zero STATEMENT: select 1/0"
	if got, keep := customerLogLine(raw, false); !keep || got != want {
		t.Fatalf("got %q, %v; want %q", got, keep, want)
	}
}

func TestCustomerLogStatementIsRedactedLikeTheMessage(t *testing.T) {
	raw := `{"level":"info","ts":"t","logger":"postgres","msg":"record","record":{"log_time":"T UTC","process_id":"1","error_severity":"ERROR","message":"boom","query":"select 's3://bucket-x/k', 'aws_secret_access_key=abc123secretvalue'"}}`
	got := publicLogLines(raw+"\n", LogSearch{Lines: 10}, false)
	if strings.Contains(got, "bucket-x") || strings.Contains(got, "abc123secretvalue") || !strings.Contains(got, "STATEMENT: select 's3://[object store]") {
		t.Fatalf("got %q", got)
	}
}

// A crash must be visible: PostgreSQL's own stderr lines with a severity stay, redacted like the rest.
func TestCustomerLogLineKeepsRawStderrWithASeverity(t *testing.T) {
	for _, severity := range []string{"LOG", "WARNING", "ERROR", "FATAL", "PANIC"} {
		for _, msg := range []string{
			"2026-12-21 05:03:33.795 UTC [21] " + severity + ":  could not write to s3://bucket-x/k",
			severity + ":  could not write to s3://bucket-x/k",
		} {
			got := publicLogLines(rawStderr(msg)+"\n", LogSearch{Lines: 10}, false)
			want := strings.Replace(msg, "bucket-x/k", "[object store]", 1) + "\n"
			if got != want {
				t.Errorf("got %q, want %q", got, want)
			}
		}
	}
}

func TestCustomerLogLineKeepsRawStderrOnOneLine(t *testing.T) {
	got, keep := customerLogLine(rawStderr("PANIC:  could not locate a valid checkpoint record\r\nat 0/1"), false)
	if !keep || got != "PANIC:  could not locate a valid checkpoint record at 0/1" {
		t.Fatalf("got %q, %v", got, keep)
	}
}
