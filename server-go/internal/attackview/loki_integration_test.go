//go:build integration

package attackview_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/excalibase/provisioning-poc/internal/attackview"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/lokitest"
)

// lokiImage is the chart's and compose's Loki.
var lokiImage = imagepull.Mirrored("grafana/loki:3.7.8@sha256:1107dd5274e0ada47e42472b7a7e71f3b2a2fe878878108f3e2f9e51528f0193")

func startLoki(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	_, here, _, _ := runtime.Caller(0)
	if err := imagepull.EnsureLocal(ctx, lokiImage); err != nil {
		t.Fatal(err)
	}
	container, err := containerstart.Start(ctx, func() (testcontainers.Container, error) {
		return testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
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
	}, terminateIfStarted)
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

// hubbleFlow is a line of Cilium's static exporter as the collector trims it:
// time, verdict, IP.source, l4.TCP.destination_port, flags, destination.namespace
// and labels. An admitted flow keeps the project namespace and the pod's labels.
func hubbleFlow(source, verdict string, syn bool, namespace string) string {
	return hubbleFlowTo(source, verdict, syn, namespace, "p1-postgres")
}

func hubbleFlowTo(source, verdict string, syn bool, namespace, cluster string) string {
	return hubbleFlowFlags(source, verdict, fmt.Sprintf(`"SYN":%t`, syn), namespace, cluster)
}

func hubbleFlowFlags(source, verdict, flags, namespace, cluster string) string {
	return fmt.Sprintf(`{"flow":{"time":"2026-12-02T10:00:00Z","verdict":%q,"IP":{"source":%q},`+
		`"l4":{"TCP":{"destination_port":5432,"flags":{%s}}},"destination":{"namespace":%q,"labels":["k8s:cnpg.io/cluster=%s"]}}}`,
		verdict, source, flags, namespace, cluster)
}

// edgeDrop is a source-range drop at the public port: before DNAT, so the
// destination is the node and the stream's namespace label is "_none".
func edgeDrop(source string, port int) string {
	return fmt.Sprintf(`{"flow":{"time":"2026-12-02T10:00:00Z","verdict":"DROPPED","drop_reason_desc":"DENIED_BY_LB_SRC_RANGE_CHECK","IP":{"source":%q,"destination":"203.0.113.10"},`+
		`"l4":{"TCP":{"destination_port":%d,"flags":{"SYN":true}}},"destination":{"labels":["reserved:host","reserved:kube-apiserver"]}}}`, source, port)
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
	pushFixtures(t, lokiURL)
	directory := mapDirectory{namespaces: map[string][]attackview.Database{"a-proj-1": {{ProjectID: "p1", Name: "alpha"}, {ProjectID: "p1b", Name: "alpha-two"}}, "b-proj-2": {{ProjectID: "p2", Name: "beta", MySQL: true}}}}
	directory.ports = map[int]attackview.Database{30001: {ProjectID: "p1", Name: "alpha"}, 30002: {ProjectID: "p2", Name: "beta", MySQL: true}}
	view := &attackview.Service{Reader: service.NewLokiReader(lokiURL, &http.Client{}), Directory: directory, EdgeAddresses: []netip.Addr{netip.MustParseAddr("203.0.113.10")}, ClusterOf: func(d attackview.Database) string {
		if d.MySQL {
			return d.ProjectID + "-mysql"
		}
		return d.ProjectID + "-postgres"
	}, Now: time.Now}
	report, err := view.Report(context.Background(), attackview.Window1h)
	if err != nil {
		t.Fatal(err)
	}
	if !report.Sources.HubbleFlows || len(report.Databases) != 3 || report.UnattributedSeries != 3 {
		t.Fatalf("report %+v", report)
	}
	byID := map[string]attackview.DatabaseView{}
	for _, database := range report.Databases {
		byID[database.ProjectID] = database
	}
	if two := byID["p1b"]; len(two.Sources) != 1 || two.Sources[0].Address != "203.0.113.77" || two.Sources[0].DroppedFlows != 1 {
		t.Errorf("second database in the namespace = %+v, want only its own flow", two)
	}
	if edge := sourceOf(byID["p1"], "198.51.100.9"); edge.DroppedFlows != 2 || edge.SynFlows != 0 {
		t.Errorf("edge drops on p1's held port = %+v, want 2 drops", edge)
	}
	if edge := sourceOf(byID["p2"], "198.51.100.9"); edge.DroppedFlows != 1 {
		t.Errorf("edge drop on the MySQL database's held port = %+v, want 1 drop (30999 is held by nobody and is unattributed)", edge)
	}
	alpha := sourceOf(byID["p1"], "203.0.113.9")
	if alpha.Address != "203.0.113.9" || alpha.DroppedFlows != 2 || alpha.SynFlows != 1 || alpha.FailedLogins != 2 {
		t.Errorf("alpha source = %+v, want 2 drops, 1 SYN (a dropped SYN is a drop, a SYN-ACK is no SYN), 2 failed logins (not-JSON, non-28P01 and other namespaces are not counted)", alpha)
	}
	beta := byID["p2"].Sources[0]
	if beta.Address != "198.51.100.4" || beta.FailedLogins != 2 {
		t.Errorf("beta source = %+v", beta)
	}
	requireNoSource(t, byID["p2"], "203.0.113.66", "a forged user name was credited as a source")
}

// pushFixtures stores every line the test reads: flows in a project namespace and
// at the public edge, and database logs of two engines.
func pushFixtures(t *testing.T, lokiURL string) {
	t.Helper()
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
	push(t, lokiURL, map[string]string{"job": "hubble-flows", "namespace": "_none"},
		edgeDrop("198.51.100.9", 30001), edgeDrop("198.51.100.9", 30001), edgeDrop("198.51.100.9", 30002), edgeDrop("198.51.100.9", 30999),
		strings.Replace(edgeDrop("198.51.100.9", 30002), "203.0.113.10", "192.0.2.77", 1))
}

type mapDirectory struct {
	namespaces map[string][]attackview.Database
	ports      map[int]attackview.Database
}

func (m mapDirectory) DatabasesByNamespace(_ context.Context, namespaces []string) (map[string][]attackview.Database, error) {
	out := map[string][]attackview.Database{}
	for _, ns := range namespaces {
		if dbs, ok := m.namespaces[ns]; ok {
			out[ns] = dbs
		}
	}
	return out, nil
}

func (m mapDirectory) DatabasesByPort(_ context.Context, ports []int, _ time.Time) (map[int]attackview.Database, error) {
	out := map[int]attackview.Database{}
	for _, port := range ports {
		if db, ok := m.ports[port]; ok {
			out[port] = db
		}
	}
	return out, nil
}

func requireNoSource(t *testing.T, view attackview.DatabaseView, address, why string) {
	t.Helper()
	if sourceOf(view, address).Address != "" {
		t.Errorf("%s: %+v", why, view.Sources)
	}
}

func sourceOf(view attackview.DatabaseView, address string) attackview.Source {
	for _, source := range view.Sources {
		if source.Address == address {
			return source
		}
	}
	return attackview.Source{}
}

// terminateIfStarted removes what a failed start left behind.
func terminateIfStarted(ctx context.Context, container testcontainers.Container) {
	if container != nil {
		_ = container.Terminate(ctx)
	}
}
