package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

// shippedLoki answers as Loki does with what the collector ships: every stored line still ends with its newline
// (Alloy's loki.source.kubernetes does not trim it), and a read returns at most the newest ?limit lines.
type shippedLoki struct {
	lines  []string // oldest first
	limits []int
}

func (f *shippedLoki) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	f.limits = append(f.limits, limit)
	var values [][]string
	for i := len(f.lines) - 1; i >= 0 && len(values) < limit; i-- {
		values = append(values, []string{strconv.Itoa(1000 + i), f.lines[i] + "\n"})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"result": []map[string]any{{"values": values}}}})
}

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

// The lines asked for are counted after the platform's own are left out.
func TestPlatformLinesDoNotUseUpTheLinesAskedFor(t *testing.T) {
	logs, loki := searchShipped(t, testOpsDB, shippedLog(20, 300), 10)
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
		`2026-12-24T09:00:05Z 13 [Warning] [MY-010926] [Server] Access denied for user 'root'@'198.51.100.4' (using password: YES)`,
	}, 100)
	for _, hidden := range []string{"moco-agent", "moco-repl", "moco-admin", "10.42.", "192.168."} {
		if strings.Contains(logs, hidden) {
			t.Fatalf("%q is shown: %q", hidden, logs)
		}
	}
	for _, kept := range []string{"user: 'shop' host: '[internal address]'", "'root'@'[internal address]'", "'root'@'198.51.100.4'"} {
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
