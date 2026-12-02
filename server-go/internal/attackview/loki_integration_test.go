//go:build integration

package attackview_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/excalibase/provisioning-poc/internal/attackview"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/testutil/lokitest"
)

// lokiImage is the chart's and compose's Loki.
const lokiImage = "grafana/loki:3.7.8@sha256:1107dd5274e0ada47e42472b7a7e71f3b2a2fe878878108f3e2f9e51528f0193"

func startLoki(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	_, here, _, _ := runtime.Caller(0)
	if err := imagepull.EnsureLocal(ctx, lokiImage); err != nil {
		t.Fatal(err)
	}
	container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        lokiImage,
			ExposedPorts: []string{"3100/tcp"},
			Cmd:          []string{"-config.file=/etc/loki/loki.yaml", "-target=all"},
			Tmpfs:        map[string]string{"/var/loki": "rw,uid=10001,gid=10001"},
			Files: []testcontainers.ContainerFile{{HostFilePath: filepath.Join(filepath.Dir(here), "testdata", "loki.yaml"),
				ContainerFilePath: "/etc/loki/loki.yaml", FileMode: 0o644}},
			WaitingFor: wait.ForHTTP("/ready").WithPort("3100/tcp").WithStartupTimeout(120 * time.Second),
		},
		Started: true,
	})
	if err != nil {
		t.Fatalf("start loki: %v", err)
	}
	t.Cleanup(func() { _ = container.Terminate(ctx) })
	lokitest.LogsOnFailure(t, container)
	host, _ := container.Host(ctx)
	port, _ := container.MappedPort(ctx, "3100/tcp")
	lokiURL := fmt.Sprintf("http://%s:%s", host, port.Port())
	lokitest.WaitAcceptsPush(t, lokiURL, lokitest.AcceptsWithin)
	return lokiURL
}

func push(t *testing.T, lokiURL string, labels map[string]string, lines ...string) {
	t.Helper()
	now := time.Now()
	values := make([][2]string, 0, len(lines))
	for i, line := range lines {
		values = append(values, [2]string{strconv.FormatInt(now.Add(time.Duration(i-len(lines))*time.Second).UnixNano(), 10), line})
	}
	body, _ := json.Marshal(map[string]any{"streams": []any{map[string]any{"stream": labels, "values": values}}})
	resp, err := http.Post(lokiURL+"/loki/api/v1/push", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("push answered %d %q", resp.StatusCode, lokitest.Body(resp))
	}
}

// hubbleFlow is a line of Cilium's static exporter: a flow in protojson, as
// api/v1/flow/flow.proto names it (IP, l4.TCP, destination.namespace).
func hubbleFlow(source, verdict string, syn bool, namespace string) string {
	return hubbleFlowTo(source, verdict, syn, namespace, "p1-postgres")
}

func hubbleFlowTo(source, verdict string, syn bool, namespace, cluster string) string {
	return hubbleFlowFlags(source, verdict, fmt.Sprintf(`"SYN":%t`, syn), namespace, cluster)
}

func hubbleFlowFlags(source, verdict, flags, namespace, cluster string) string {
	return fmt.Sprintf(`{"flow":{"time":"2026-12-02T10:00:00Z","verdict":%q,"IP":{"source":%q,"destination":"10.42.0.7","ipVersion":"IPv4"},`+
		`"l4":{"TCP":{"source_port":51000,"destination_port":5432,"flags":{%s}}},"destination":{"namespace":%q,"pod_name":%q,"labels":["k8s:cnpg.io/cluster=%s","k8s:cnpg.io/podRole=instance","k8s:io.kubernetes.pod.namespace=a-proj-1"]},`+
		`"Type":"L3_L4","node_name":"node-1","drop_reason_desc":"DROP_NOT_IN_SRC_RANGE"},"node_name":"node-1","time":"2026-12-02T10:00:00Z"}`,
		verdict, source, flags, namespace, cluster+"-1", cluster)
}

func cnpgLogin(from string) string {
	return cnpgRecord(from, "28P01", `password authentication failed for user \"app\"`)
}

// cnpgRecord is CNPG's JSON log line for one server log record.
func cnpgRecord(from, sqlState, message string) string {
	return fmt.Sprintf(`{"level":"info","ts":"2026-12-02T10:00:00Z","logger":"postgres","msg":"record","record":{"connection_from":%q,`+
		`"error_severity":"FATAL","sql_state_code":%q,"message":"%s"}}`, from, sqlState, message)
}

// mysqlForged is a login whose user name is built to look like an address: only the last host is the caller's.
const mysqlForged = `2026-12-02T10:00:01.000000Z 32 [Warning] [MY-010926] [Server] Access denied for user 'a'@'203.0.113.66'@'198.51.100.4' (using password: NO)`

const mysqlDenied = `2026-12-02T10:00:00.000000Z 31 [Warning] [MY-010926] [Server] Access denied for user 'root'@'198.51.100.4' (using password: YES)`

func TestRealLoki_FixedQueriesGroupFlowsAndLoginsPerNamespaceAndAddress(t *testing.T) {
	lokiURL := startLoki(t)
	push(t, lokiURL, map[string]string{"job": "hubble-flows", "namespace": "a-proj-1"},
		hubbleFlow("203.0.113.9", "DROPPED", false, "a-proj-1"), hubbleFlow("203.0.113.9", "DROPPED", true, "a-proj-1"),
		hubbleFlow("203.0.113.9", "FORWARDED", true, "a-proj-1"),
		hubbleFlowFlags("203.0.113.9", "FORWARDED", `"SYN":true,"ACK":true`, "a-proj-1", "p1-postgres"))
	push(t, lokiURL, map[string]string{"job": "hubble-flows", "namespace": "other-ns"}, hubbleFlow("203.0.113.9", "DROPPED", false, "other-ns"))
	push(t, lokiURL, map[string]string{"namespace": "a-proj-1", "cnpg_io_cluster": "p1-postgres"}, cnpgLogin("203.0.113.9:40000"), cnpgLogin("203.0.113.9:40001"), "not json password authentication failed",
		cnpgRecord("203.0.113.9:40002", "00000", "tenant RAISE LOG: password authentication failed"))
	push(t, lokiURL, map[string]string{"namespace": "b-proj-2", "container": "mysqld", "app_kubernetes_io_instance": "p2-mysql"}, mysqlDenied, mysqlForged)
	push(t, lokiURL, map[string]string{"namespace": "kube-system"}, cnpgLogin("192.0.2.1:1"))

	push(t, lokiURL, map[string]string{"job": "hubble-flows", "namespace": "a-proj-1"}, hubbleFlowTo("203.0.113.77", "DROPPED", false, "a-proj-1", "p1b-postgres"),
		hubbleFlowTo("203.0.113.78", "DROPPED", false, "a-proj-1", "no-such-postgres"))
	directory := mapDirectory{"a-proj-1": {{ProjectID: "p1", Name: "alpha"}, {ProjectID: "p1b", Name: "alpha-two"}}, "b-proj-2": {{ProjectID: "p2", Name: "beta", MySQL: true}}}
	view := &attackview.Service{Reader: service.NewLokiReader(lokiURL, &http.Client{}), Directory: directory, ClusterOf: func(d attackview.Database) string {
		if d.MySQL {
			return d.ProjectID + "-mysql"
		}
		return d.ProjectID + "-postgres"
	}, Now: time.Now}
	report, err := view.Report(context.Background(), attackview.Window1h)
	if err != nil {
		t.Fatal(err)
	}
	if !report.Sources.HubbleFlows || len(report.Databases) != 3 || report.UnattributedSeries != 1 {
		t.Fatalf("report %+v", report)
	}
	byID := map[string]attackview.DatabaseView{}
	for _, database := range report.Databases {
		byID[database.ProjectID] = database
	}
	if two := byID["p1b"]; len(two.Sources) != 1 || two.Sources[0].Address != "203.0.113.77" || two.Sources[0].DroppedFlows != 1 {
		t.Errorf("second database in the namespace = %+v, want only its own flow", two)
	}
	alpha := byID["p1"].Sources[0]
	if alpha.Address != "203.0.113.9" || alpha.DroppedFlows != 2 || alpha.SynFlows != 1 || alpha.FailedLogins != 2 {
		t.Errorf("alpha source = %+v, want 2 drops, 1 SYN (a dropped SYN is a drop, a SYN-ACK is no SYN), 2 failed logins (not-JSON, non-28P01 and other namespaces are not counted)", alpha)
	}
	beta := byID["p2"].Sources[0]
	if beta.Address != "198.51.100.4" || beta.FailedLogins != 2 {
		t.Errorf("beta source = %+v", beta)
	}
	for _, source := range byID["p2"].Sources {
		if source.Address == "203.0.113.66" {
			t.Errorf("a forged user name was credited as a source: %+v", byID["p2"].Sources)
		}
	}
}

type mapDirectory map[string][]attackview.Database

func (m mapDirectory) DatabasesByNamespace(_ context.Context, namespaces []string) (map[string][]attackview.Database, error) {
	out := map[string][]attackview.Database{}
	for _, ns := range namespaces {
		if dbs, ok := m[ns]; ok {
			out[ns] = dbs
		}
	}
	return out, nil
}
