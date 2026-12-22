//go:build integration

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/lokitest"
)

// startCustomerLinesLoki runs the chart's Loki version with the single-host compose config.
func startCustomerLinesLoki(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	image := imagepull.Mirrored("grafana/loki:3.7.8@sha256:1107dd5274e0ada47e42472b7a7e71f3b2a2fe878878108f3e2f9e51528f0193")
	_, here, _, _ := runtime.Caller(0)
	config := filepath.Join(filepath.Dir(here), "..", "..", "..", "deploy", "single-host", "loki", "loki.yaml")
	if err := imagepull.EnsureLocal(ctx, image); err != nil {
		t.Fatal(err)
	}
	container, err := containerstart.Start(ctx, func() (testcontainers.Container, error) {
		return testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{
				Image:        image,
				ExposedPorts: []string{"3100/tcp"},
				Cmd:          []string{"-config.file=/etc/loki/loki.yaml", "-config.expand-env=true"},
				Env:          map[string]string{"LOG_RETENTION": "168h", "LOG_RETENTION_FREE": "24h"},
				Tmpfs:        map[string]string{"/loki": "rw,uid=10001,gid=10001"},
				Files:        []testcontainers.ContainerFile{{HostFilePath: config, ContainerFilePath: "/etc/loki/loki.yaml", FileMode: 0o644}},
				WaitingFor:   wait.ForHTTP("/ready").WithPort("3100/tcp").WithStartupTimeout(120 * time.Second),
			},
			Started: true,
		})
	}, func(_ context.Context, c testcontainers.Container) { _ = testcontainers.TerminateContainer(c) })
	if err != nil {
		t.Fatalf("start loki: %v", err)
	}
	t.Cleanup(func() { _ = container.Terminate(ctx) })
	lokitest.LogsOnFailure(t, container)
	host, _ := container.Host(ctx)
	port, _ := container.MappedPort(ctx, "3100/tcp")
	url := fmt.Sprintf("http://%s:%s", host, port.Port())
	lokitest.WaitAcceptsPush(t, url, lokitest.AcceptsWithin)
	return url
}

// pushContainerLines stores lines as the collector labels a database pod's containers.
func pushContainerLines(t *testing.T, lokiURL, container string, at time.Time, lines ...string) {
	t.Helper()
	values := make([][2]string, len(lines))
	for i, line := range lines {
		values[i] = [2]string{strconv.FormatInt(at.UnixNano()+int64(i), 10), line}
	}
	payload, err := json.Marshal(map[string]any{"streams": []any{map[string]any{
		"stream": map[string]string{"namespace": testOpsDBNS, "cnpg_io_cluster": testOpsDB + "-postgres", "container": container},
		"values": values,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(lokiURL+"/loki/api/v1/push", "application/json", strings.NewReader(string(payload)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("push: %d %s", resp.StatusCode, lokitest.Body(resp))
	}
}

// EXC-1080: against a real Loki, the Logs page and a drain read PostgreSQL's own text only.
func TestRealLokiGivesTheCustomerOnlyTheDatabasesLines(t *testing.T) {
	lokiURL := startCustomerLinesLoki(t)
	at := time.Now().Add(-time.Minute)
	pushContainerLines(t, lokiURL, "postgres", at, sampleWarning, sampleManager, sampleError)
	pushContainerLines(t, lokiURL, "plugin-barman-cloud", at.Add(time.Second), "Executing barman-cloud-wal-archive")
	pushContainerLines(t, lokiURL, "bootstrap-controller", at.Add(2*time.Second), "init container line")
	// The gateway's line is newer than the first database line and older than the last.
	pushContainerLines(t, lokiURL, "documentdb-gateway", at.Add(time.Nanosecond), "gateway line")
	svc, store, _ := setupOpsTest(t)
	svc.SetLokiURL(lokiURL)

	want := []string{unwrappedWarning, unwrappedError}
	var got string
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
		out, err := svc.SearchLogs(context.Background(), testOpsDB, LogSearch{Lines: 100})
		if got = out; err == nil && strings.Contains(out, "duplicate key") {
			break
		}
	}
	// The newest lines come first from Loki.
	if got != want[1]+"\n"+want[0]+"\n" {
		t.Fatalf("Logs page = %q", got)
	}

	inst := &domain.DatabaseInstance{ProjectID: testOpsDB, Namespace: testOpsDBNS, DBType: domain.PostgreSQL, Infra: domain.NewInfraNames(testOpsDB)}
	lines, err := NewLokiReader(lokiURL, &http.Client{}).ReadLines(context.Background(), drainLogSelector(inst),
		at.Add(-time.Second).UnixNano(), time.Now().UnixNano(), 100)
	if err != nil {
		t.Fatal(err)
	}
	if shown := shownLines(lines); len(lines) != 3 || len(shown) != 2 || shown[0].Line != want[0] || shown[1].Line != want[1] {
		t.Fatalf("drain read %+v", lines)
	}

	project, err := store.FindByProjectID(testOpsDB)
	if err != nil {
		t.Fatal(err)
	}
	project.DocumentDB = true
	if err := store.Update(project); err != nil {
		t.Fatal(err)
	}
	inst.DocumentDB = true
	got, err = svc.SearchLogs(context.Background(), testOpsDB, LogSearch{Lines: 100})
	if err != nil || got != want[1]+"\ngateway line\n"+want[0]+"\n" {
		t.Fatalf("DocumentDB Logs page = %q, %v", got, err)
	}
	lines, err = NewLokiReader(lokiURL, &http.Client{}).ReadLines(context.Background(), drainLogSelector(inst),
		at.Add(-time.Second).UnixNano(), time.Now().UnixNano(), 100)
	if err != nil {
		t.Fatal(err)
	}
	if shown := shownLines(lines); len(shown) != 3 || shown[1].Line != "gateway line" {
		t.Fatalf("DocumentDB drain read %+v", lines)
	}
}

// Against a real Loki, neither the Logs page, a search nor a drain carries a password, the gateway image's wrapper
// line or the operator's command.
func TestRealLokiLinesHidePasswordsAndThePlatform(t *testing.T) {
	lokiURL := startCustomerLinesLoki(t)
	at := time.Now().Add(-time.Minute)
	pushContainerLines(t, lokiURL, "postgres", at, alterRoleRecord, archiveFailed)
	pushContainerLines(t, lokiURL, "documentdb-gateway", at.Add(time.Second),
		"gateway guard: role probe failing: psql: error: connection refused", "gateway line")
	svc, store, _ := setupOpsTest(t)
	svc.SetLokiURL(lokiURL)
	inst, err := store.FindByProjectID(testOpsDB)
	if err != nil {
		t.Fatal(err)
	}
	inst.DocumentDB = true
	if err := store.Update(inst); err != nil {
		t.Fatal(err)
	}

	want := "gateway line\n" + archiveShown + "\n" + alterRoleShown + "\n"
	var got string
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
		out, err := svc.SearchLogs(context.Background(), testOpsDB, LogSearch{Lines: 100})
		if got = out; err == nil && out == want {
			break
		}
	}
	if got != want {
		t.Fatalf("Logs page = %q", got)
	}
	if found, err := svc.SearchLogs(context.Background(), testOpsDB, LogSearch{Lines: 100, Term: "S3cret"}); err != nil || found != "" {
		t.Fatalf("a search for the password found %q, %v", found, err)
	}
	lines, err := NewLokiReader(lokiURL, &http.Client{}).ReadLines(context.Background(), drainLogSelector(inst),
		at.Add(-time.Second).UnixNano(), time.Now().UnixNano(), 100)
	if err != nil {
		t.Fatal(err)
	}
	var drained []string
	for _, line := range shownLines(lines) {
		drained = append(drained, line.Line)
	}
	if strings.Join(drained, "\n") != alterRoleShown+"\n"+archiveShown+"\ngateway line" {
		t.Fatalf("drain read %q", drained)
	}
}
