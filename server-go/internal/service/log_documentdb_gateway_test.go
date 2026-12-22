package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const (
	gatewayPod    = testOpsDBNS + "/" + testOpsDB + "-postgres-1"
	gatewayLine   = "gateway listening, backups at s3://bucket-x/k"
	gatewayShown  = "gateway listening, backups at s3://[object store]"
	documentDBSel = `{namespace="n",cnpg_io_cluster="p1-postgres",container=~"postgres|documentdb-gateway"}`
)

func documentDBInstance(documentDB bool) *domain.DatabaseInstance {
	return &domain.DatabaseInstance{ProjectID: "p1", Namespace: "n", DBType: domain.PostgreSQL,
		DocumentDB: documentDB, Infra: domain.NewInfraNames("p1")}
}

// The gateway is a DocumentDB project's database front end; no other project's selector names it.
func TestDocumentDBSelectorAddsOnlyTheGateway(t *testing.T) {
	for _, selector := range []func(*domain.DatabaseInstance) string{databaseLogSelector, drainLogSelector} {
		if got := selector(documentDBInstance(true)); got != documentDBSel {
			t.Errorf("DocumentDB selector = %s", got)
		}
		want := `{namespace="n",cnpg_io_cluster="p1-postgres",container="postgres"}`
		if got := selector(documentDBInstance(false)); got != want {
			t.Errorf("Postgres selector = %s", got)
		}
	}
}

func documentDBLogService(t *testing.T, documentDB bool) (*ProvisioningService, map[string]string) {
	t.Helper()
	svc, store, mock := setupOpsTest(t)
	inst, err := store.FindByProjectID(testOpsDB)
	if err != nil {
		t.Fatal(err)
	}
	inst.DocumentDB = documentDB
	if err := store.Update(inst); err != nil {
		t.Fatal(err)
	}
	return svc, mock.PodLogs
}

func TestPodLogFallbackReadsTheGatewayOfADocumentDBProjectOnly(t *testing.T) {
	for _, c := range []struct {
		documentDB bool
		want       string
	}{{true, "LOG:  ready\n" + gatewayShown + "\n"}, {false, "LOG:  ready\n"}} {
		svc, logs := documentDBLogService(t, c.documentDB)
		logs[gatewayPod+"/postgres"] = "LOG:  ready\n"
		logs[gatewayPod+"/documentdb-gateway"] = gatewayLine
		logs[gatewayPod+"/plugin-barman-cloud"] = "sidecar\n"
		got, err := svc.SearchLogs(context.Background(), testOpsDB, LogSearch{Lines: 10})
		if err != nil || got != c.want {
			t.Errorf("documentDB %v: got %q, %v; want %q", c.documentDB, got, err, c.want)
		}
	}
}

// Neither container's lines push the other's off the page.
func TestPodLogFallbackSharesTheLinesAskedFor(t *testing.T) {
	for _, c := range []struct {
		postgres, gateway string
		lines             int
		want              string
	}{
		{"p1\np2\np3\n", "g1\ng2\ng3\n", 4, "p2\np3\ng2\ng3\n"},
		{"p1\np2\np3\np4\n", "g1\n", 4, "p2\np3\np4\ng1\n"},
		{"p1\n", "g1\ng2\ng3\ng4\n", 4, "p1\ng2\ng3\ng4\n"},
		{"", "g1\ng2\n", 1, "g2\n"},
		{"p1\np2\n", "", 1, "p2\n"},
	} {
		svc, logs := documentDBLogService(t, true)
		logs[gatewayPod+"/postgres"] = c.postgres
		logs[gatewayPod+"/documentdb-gateway"] = c.gateway
		got, err := svc.SearchLogs(context.Background(), testOpsDB, LogSearch{Lines: c.lines})
		if err != nil || got != c.want {
			t.Errorf("%q + %q: got %q, %v; want %q", c.postgres, c.gateway, got, err, c.want)
		}
	}
}

// A gateway that cannot be read leaves the database's lines.
func TestPodLogFallbackWithoutAGatewayLogKeepsPostgres(t *testing.T) {
	svc, logs := documentDBLogService(t, true)
	logs[gatewayPod+"/postgres"] = "LOG:  ready\n"
	got, err := svc.SearchLogs(context.Background(), testOpsDB, LogSearch{Lines: 10})
	if err != nil || got != "LOG:  ready\n" {
		t.Fatalf("got %q, %v", got, err)
	}
}

// Two containers are two Loki streams: the lines kept are the newest of both, newest first.
func TestLogsPageOrdersTheLinesOfAllStreams(t *testing.T) {
	stream := func(values ...[]string) map[string]any { return map[string]any{"values": values} }
	at := func(n int, line string) []string {
		return []string{strconv.FormatInt(time.Now().Add(-time.Hour).Unix()+int64(n), 10) + "000000000", line}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"result": []any{
			stream(at(3, "p3"), at(1, "p1")), stream(at(4, "g4"), at(2, "g2")),
		}}})
	}))
	defer server.Close()
	svc, _ := documentDBLogService(t, true)
	svc.SetLokiURL(server.URL)
	got, err := svc.SearchLogs(context.Background(), testOpsDB, LogSearch{Lines: 3})
	if err != nil || got != "g4\np3\ng2\n" {
		t.Fatalf("got %q, %v", got, err)
	}
}
