//go:build integration

package service

import (
	"context"
	"strings"
	"testing"
	"time"
)

// EXC-1266: a real Loki takes the query's filters, and lines shipped with their newline come back without blanks.
func TestRealLokiCountsTheDatabasesLinesOnly(t *testing.T) {
	t.Parallel()
	lokiURL := startCustomerLinesLoki(t)
	quoting := strings.Replace(customerRecord(20), `"message":"mine 20"`, `"message":"\"user_name\":\"cnpg_metrics_exporter\" \"logger\":\"x\""`, 1)
	var shipped []string
	for i := range 20 {
		shipped = append(shipped, customerRecord(i)+"\n")
	}
	shipped = append(shipped, quoting+"\n")
	for range 300 {
		shipped = append(shipped, operatorLine+"\n",
			strings.Replace(customerRecord(99), `"user_name":"app"`, `"user_name":"`+platformLogRoles[0]+`"`, 1)+"\n")
	}
	pushContainerLines(t, lokiURL, "postgres", time.Now().Add(-time.Minute), shipped...)

	svc, _, _ := setupOpsTest(t)
	svc.SetLokiURL(lokiURL)
	logs, err := svc.SearchLogs(context.Background(), testOpsDB, LogSearch{Lines: 10})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(logs, "\n"), "\n")
	if len(lines) != 10 || strings.Contains(logs, "\n\n") || !strings.Contains(lines[0], "cnpg_metrics_exporter") ||
		!strings.HasPrefix(lines[1], "t19 ") {
		t.Fatalf("logs = %q", logs)
	}
}
