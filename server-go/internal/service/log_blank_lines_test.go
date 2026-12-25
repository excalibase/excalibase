package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// shippedLoki answers as Loki does with what the collector ships: every stored line still ends with its newline
// (Alloy's loki.source.kubernetes does not trim it), and a read returns at most the newest ?limit lines.
type shippedLoki struct {
	lines  []string // oldest first
	limits []int
	starts []time.Time
}

func (f *shippedLoki) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	f.limits = append(f.limits, limit)
	start, _ := strconv.ParseInt(r.URL.Query().Get("start"), 10, 64)
	f.starts = append(f.starts, time.Unix(0, start))
	keep := lineFilters(r.URL.Query().Get("query"))
	var values [][]string
	for i := len(f.lines) - 1; i >= 0 && len(values) < limit; i-- {
		if !keep(f.lines[i]) {
			continue
		}
		values = append(values, []string{strconv.Itoa(1000 + i), f.lines[i] + "\n"})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"result": []map[string]any{{"values": values}}}})
}

var lineFilter = regexp.MustCompile(` (\|~|!~|!=) ("(?:[^"\\]|\\.)*")`)

// lineFilters is the query's line filters as Loki applies them, one after another.
func lineFilters(query string) func(string) bool {
	found := lineFilter.FindAllStringSubmatch(query, -1)
	return func(line string) bool {
		for _, filter := range found {
			operand, _ := strconv.Unquote(filter[2])
			switch {
			case filter[1] == "|~" && !regexp.MustCompile(operand).MatchString(line),
				filter[1] == "!~" && regexp.MustCompile(operand).MatchString(line),
				filter[1] == "!=" && strings.Contains(line, operand):
				return false
			}
		}
		return true
	}
}

// noiseLine is a line the query cannot tell from the database's own: only the reader drops it.
const noiseLine = `{"level":"info","logger":"postgres","msg":"LOG:  ending log output to stderr","logging_pod":"x-1"}`

func customerRecord(n int) string {
	return fmt.Sprintf(`{"level":"info","logger":"postgres","msg":"record","record":{"log_time":"t%d","process_id":"7",`+
		`"user_name":"app","error_severity":"LOG","message":"mine %d"}}`, n, n)
}

const operatorLine = `{"level":"info","logger":"instance-manager","msg":"Reconciling","logging_pod":"x-1"}`

func shippedLog(customer, operator int) []string {
	var lines []string
	for i := range customer {
		lines = append(lines, customerRecord(i))
	}
	for range operator {
		lines = append(lines, operatorLine)
	}
	return lines
}

func noisyLog(customer, noise int) []string {
	lines := shippedLog(customer, 0)
	for range noise {
		lines = append(lines, noiseLine)
	}
	return lines
}

// A live-tail poll reads from the last line it holds and no more, however little is left after filtering.
func TestAPollReadsOnceAndOnlyFromTheLastLine(t *testing.T) {
	svc, _, _ := setupOpsTest(t)
	loki := &shippedLoki{lines: noisyLog(20, 300)}
	server := httptest.NewServer(loki)
	defer server.Close()
	svc.SetLokiURL(server.URL)
	after := time.Now().Add(-time.Minute)
	if _, err := svc.SearchLogs(context.Background(), testOpsDB, LogSearch{Lines: 10, Since: time.Hour, After: after}); err != nil {
		t.Fatal(err)
	}
	if len(loki.limits) != 1 || loki.limits[0] != 10 {
		t.Fatalf("limits = %v, want one read of 10", loki.limits)
	}
	if early := after.Sub(loki.starts[0]); early < 25*time.Second || early > 35*time.Second {
		t.Fatalf("read started %v before the last line", early)
	}
}

// A last line older than the range does not widen it.
func TestAPollNeverReadsFurtherBackThanTheRange(t *testing.T) {
	svc, _, _ := setupOpsTest(t)
	loki := &shippedLoki{lines: []string{customerRecord(1)}}
	server := httptest.NewServer(loki)
	defer server.Close()
	svc.SetLokiURL(server.URL)
	if _, err := svc.SearchLogs(context.Background(), testOpsDB, LogSearch{Lines: 10, Since: time.Hour, After: time.Now().Add(-48 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if back := time.Since(loki.starts[0]); back > time.Hour+time.Minute {
		t.Fatalf("read %v back", back)
	}
}

func searchShipped(t *testing.T, projectID string, lines []string, asked int) (string, *shippedLoki) {
	t.Helper()
	svc, store, mock := setupOpsTest(t)
	if projectID != testOpsDB {
		seedMySQLProject(t, store, mock)
	}
	loki := &shippedLoki{lines: lines}
	server := httptest.NewServer(loki)
	t.Cleanup(server.Close)
	svc.SetLokiURL(server.URL)
	logs, err := svc.SearchLogs(context.Background(), projectID, LogSearch{Lines: asked})
	if err != nil {
		t.Fatalf("SearchLogs: %v", err)
	}
	return logs, loki
}

// EXC-1266: an answer holds log lines only, no empty ones.
func TestStoredLinesComeBackWithoutBlankLines(t *testing.T) {
	logs, _ := searchShipped(t, testOpsDB, []string{customerRecord(1), operatorLine, "", customerRecord(2)}, 100)
	if want := "t2 [7] LOG: mine 2\nt1 [7] LOG: mine 1\n"; logs != want {
		t.Fatalf("logs = %q, want %q", logs, want)
	}
}

// The query leaves the platform's lines in the store, so the limit counts the database's lines.
func TestTheQueryLeavesThePlatformsLinesInTheStore(t *testing.T) {
	lines := shippedLog(20, 300)
	for _, user := range []string{platformLogRoles[0], "cnpg_metrics_exporter", "held_restore_0123456789abcdef"} {
		lines = append(lines, strings.Replace(customerRecord(99), `"user_name":"app"`, `"user_name":"`+user+`"`, 1))
	}
	lines = append(lines, strings.Replace(customerRecord(98), `"user_name":"app"`, `"backend_type":"walsender"`, 1),
		`{"level":"info","ts":"x","msg":"no logger","logging_pod":"x-1"}`)
	logs, loki := searchShipped(t, testOpsDB, lines, 10)
	if got := strings.Count(logs, "\n"); got != 10 || !strings.HasPrefix(logs, "t19 ") {
		t.Fatalf("logs = %q", logs)
	}
	if len(loki.limits) != 1 {
		t.Fatalf("limits = %v, want one read", loki.limits)
	}
}

// The lines asked for are counted after what only the reader drops.
func TestPlatformLinesDoNotUseUpTheLinesAskedFor(t *testing.T) {
	logs, loki := searchShipped(t, testOpsDB, noisyLog(20, 300), 10)
	if got := strings.Count(logs, "\n"); got != 10 {
		t.Fatalf("%d lines, want 10: %q", got, logs)
	}
	if !strings.HasPrefix(logs, "t19 ") {
		t.Fatalf("newest customer line not first: %q", logs)
	}
	if len(loki.limits) != 2 || loki.limits[1] != maxLogLines {
		t.Fatalf("limits = %v", loki.limits)
	}
}

// A second read is made only when it can find more.
func TestOneReadWhenTheSourceHasNoMore(t *testing.T) {
	for name, log := range map[string][]string{"short log": shippedLog(2, 3), "full answer": shippedLog(50, 0)} {
		_, loki := searchShipped(t, testOpsDB, log, 10)
		if len(loki.limits) != 1 {
			t.Fatalf("%s: limits = %v", name, loki.limits)
		}
	}
}

func TestPodLogPlatformLinesDoNotUseUpTheLinesAskedFor(t *testing.T) {
	svc, _, mock := setupOpsTest(t)
	mock.PodLogs[testOpsDBNS+"/ops-db-postgres-1"] = strings.Join(shippedLog(20, 300), "\n") + "\n\n"
	logs, err := svc.SearchLogs(context.Background(), testOpsDB, LogSearch{Lines: 10})
	if err != nil {
		t.Fatalf("SearchLogs: %v", err)
	}
	if got := strings.Count(logs, "\n"); got != 10 || strings.Contains(logs, "\n\n") {
		t.Fatalf("%d lines: %q", got, logs)
	}
}

// MySQL: MOCO's own logins are not the customer's, and a connection's private address is the platform's.
func TestMySQLLogShowsNoPlatformLoginOrInternalAddress(t *testing.T) {
	logs, _ := searchShipped(t, "my-a", []string{
		`2026-12-24T09:00:00Z 8 [Note] [MY-010914] [Server] Aborted connection 8 to db: 'unconnected' user: 'moco-agent' host: '10.42.1.9' (Got an error reading communication packets).`,
		`2026-12-24T09:00:01Z 9 [System] [MY-010562] [Repl] Replica I/O thread: connected to source 'moco-repl@moco-my-a-mysql-0.moco-my-a-mysql.org1-my-a.svc:3306'`,
		`2026-12-24T09:00:02Z 10 [Warning] [MY-010055] [Server] Access denied for user 'moco-admin'@'10.42.1.9'`,
		`2026-12-24T09:00:03Z 11 [Note] [MY-010914] [Server] Aborted connection 11 to db: 'app' user: 'shop' host: '10.42.3.4' (Got timeout reading communication packets).`,
		`2026-12-24T09:00:04Z 12 [Warning] [MY-010926] [Server] Access denied for user 'root'@'192.168.4.2' (using password: YES)`,
		`2026-12-24T09:00:06Z 14 [Warning] [MY-010055] [Server] IP address '10.42.5.6' could not be resolved: Name or service not known`,
		`2026-12-24T09:00:05Z 13 [Warning] [MY-010926] [Server] Access denied for user 'root'@'198.51.100.4' (using password: YES)`,
	}, 100)
	for _, hidden := range []string{"moco-agent", "moco-repl", "moco-admin", "10.42.", "192.168."} {
		if strings.Contains(logs, hidden) {
			t.Fatalf("%q is shown: %q", hidden, logs)
		}
	}
	for _, kept := range []string{"user: 'shop' host: '[internal address]'", "'root'@'[internal address]'", "'root'@'198.51.100.4'", "IP address '[internal address]' could not be resolved"} {
		if !strings.Contains(logs, kept) {
			t.Fatalf("missing %q: %q", kept, logs)
		}
	}
}

// A drain forwards the line without the collector's newline, and nothing for an empty one.
func TestDrainLinesCarryNoNewline(t *testing.T) {
	body := `{"data":{"result":[{"values":[["1","[System] ready\n"],["2","\n"]]}]}}`
	lines, err := decodeStreamLines(json.NewDecoder(strings.NewReader(body)), false)
	if err != nil || len(lines) != 2 || lines[0].Line != "[System] ready" || lines[1].Line != "" {
		t.Fatalf("lines = %+v, err = %v", lines, err)
	}
}
