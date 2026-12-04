package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// A search term is a literal, case-insensitive line filter: quotes, braces and
// regex metacharacters stay inside the LogQL string and match themselves.
func TestLogSearchTermIsALiteralCaseInsensitiveLineFilter(t *testing.T) {
	for _, term := range []string{
		"relation does not exist",
		`a"b\c`,
		`"} or {namespace=~".+`,
		".*",
		"(unclosed[",
		"`backtick`",
	} {
		t.Run(term, func(t *testing.T) {
			logql := projectLogQL(postgresLogSelector("org1-proj-a", domain.NewInfraNames("proj-a")), term)
			selector := `{namespace="org1-proj-a",cnpg_io_cluster="proj-a-postgres"}`
			if !strings.HasPrefix(logql, selector+" |~ ") {
				t.Fatalf("logql = %s, want the project selector then one line filter", logql)
			}
			pattern, err := strconv.Unquote(strings.TrimPrefix(logql, selector+" |~ "))
			if err != nil {
				t.Fatalf("the filter is not one quoted string: %v (%s)", err, logql)
			}
			filter, err := regexp.Compile(pattern)
			if err != nil {
				t.Fatalf("filter %q does not compile: %v", pattern, err)
			}
			if !filter.MatchString("before " + strings.ToUpper(term) + " after") {
				t.Fatalf("filter %q misses a line containing the term", pattern)
			}
			if filter.MatchString("a line without it") {
				t.Fatalf("filter %q matches a line without the term", pattern)
			}
		})
	}
	if got := projectLogQL(postgresLogSelector("org1-proj-a", domain.NewInfraNames("proj-a")), ""); got != `{namespace="org1-proj-a",cnpg_io_cluster="proj-a-postgres"}` {
		t.Fatalf("no term: %s", got)
	}
}

func TestLogSearchRefusesUnusableTerms(t *testing.T) {
	svc, _, _ := setupOpsTest(t)
	for name, term := range map[string]string{
		"too long":     strings.Repeat("x", maxLogSearchTerm+1),
		"control char": "a\nb",
		"not utf-8":    "\xff",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := svc.SearchLogs(context.Background(), testOpsDB, LogSearch{Lines: 10, Term: term})
			if !errors.Is(err, ErrInvalidLogSearch) {
				t.Fatalf("err = %v, want ErrInvalidLogSearch", err)
			}
		})
	}
}

// fakeLoki stores lines per namespace and answers query_range the way Loki
// would for the selector and line filter provisioning sends.
type fakeLoki struct {
	lines   map[string][]string
	queries []string
	starts  []int64
}

var selectorPattern = regexp.MustCompile(`^\{namespace="([^"]+)",(cnpg_io_cluster="[^"]+"|app_kubernetes_io_instance="[^"]+",container="mysqld")\}(?: \|~ (".*"))?$`)

func (f *fakeLoki) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query().Get("query")
	f.queries = append(f.queries, query)
	start, _ := strconv.ParseInt(r.URL.Query().Get("start"), 10, 64)
	f.starts = append(f.starts, start)
	match := selectorPattern.FindStringSubmatch(query)
	if match == nil {
		http.Error(w, "unexpected query", http.StatusBadRequest)
		return
	}
	filter := regexp.MustCompile("")
	if match[3] != "" {
		pattern, _ := strconv.Unquote(match[3])
		filter = regexp.MustCompile(pattern)
	}
	var values [][]string
	for _, line := range f.lines[match[1]] {
		if filter.MatchString(line) {
			values = append(values, []string{"1", line})
		}
	}
	result := []map[string]any{{"values": values}}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"result": result}})
}

// A project's search reads its own namespace only: project B's lines never
// reach project A, whatever A searches for.
func TestLogSearchReadsOnlyTheProjectsOwnLogs(t *testing.T) {
	svc, store, _ := setupOpsTest(t)
	port := 5432
	if err := store.Create(&domain.DatabaseInstance{
		ProjectID: "proj-b", OrgID: "org2", Namespace: "org2-proj-b",
		DBType: domain.PostgreSQL, Tier: domain.Free, Status: "ACTIVE", PostgresVersion: "17",
		Host: "h.local", Port: &port, DatabaseName: "app", Username: "app", SSLMode: "require",
	}); err != nil {
		t.Fatal(err)
	}
	loki := &fakeLoki{lines: map[string][]string{
		testOpsDBNS:   {"ERROR: secret-marker in project A"},
		"org2-proj-b": {"ERROR: secret-marker in project B"},
	}}
	server := httptest.NewServer(loki)
	defer server.Close()
	svc.SetLokiURL(server.URL)

	logs, err := svc.SearchLogs(context.Background(), testOpsDB, LogSearch{Lines: 100, Term: "SECRET-MARKER"})
	if err != nil {
		t.Fatalf("SearchLogs: %v", err)
	}
	if !strings.Contains(logs, "project A") || strings.Contains(logs, "project B") {
		t.Fatalf("project A's search returned %q", logs)
	}
	want := `{namespace="` + testOpsDBNS + `",cnpg_io_cluster="` + testOpsDB + `-postgres"}`
	if len(loki.queries) != 1 || !strings.HasPrefix(loki.queries[0], want+" |~ ") {
		t.Fatalf("queries = %q, want A's selector", loki.queries)
	}
}

func TestLogSearchLooksBackAsFarAsAsked(t *testing.T) {
	svc, _, _ := setupOpsTest(t)
	loki := &fakeLoki{lines: map[string][]string{testOpsDBNS: {"one"}}}
	server := httptest.NewServer(loki)
	defer server.Close()
	svc.SetLokiURL(server.URL)

	for since, want := range map[time.Duration]time.Duration{0: time.Hour, 7 * 24 * time.Hour: 7 * 24 * time.Hour} {
		before := time.Now()
		if _, err := svc.SearchLogs(context.Background(), testOpsDB, LogSearch{Lines: 10, Since: since}); err != nil {
			t.Fatal(err)
		}
		start := time.Unix(0, loki.starts[len(loki.starts)-1])
		if got := before.Sub(start); got < want-time.Minute || got > want+time.Minute {
			t.Fatalf("since %v: searched back %v, want %v", since, got, want)
		}
	}
}

// Without Loki the term filters the live pod log, as Studio used to do itself.
func TestLogSearchWithoutLokiFiltersThePodLog(t *testing.T) {
	svc, _, mock := setupOpsTest(t)
	mock.PodLogs[testOpsDBNS+"/ops-db-postgres-1"] = "checkpoint starting\nERROR: Relation X\nconnection received\n"

	logs, err := svc.SearchLogs(context.Background(), testOpsDB, LogSearch{Lines: 50, Term: "relation x"})
	if err != nil {
		t.Fatalf("SearchLogs: %v", err)
	}
	if logs != "ERROR: Relation X\n" {
		t.Fatalf("logs = %q", logs)
	}
	assertNoExecIntoThePod(t, mock)
}

// Loki holds nothing yet for a pod the collector has not shipped: the live pod
// log answers instead of an empty page.
func TestLogSearchFallsBackToThePodLogWhenLokiHasNoLines(t *testing.T) {
	svc, _, mock := setupOpsTest(t)
	mock.PodLogs[testOpsDBNS+"/ops-db-postgres-1"] = "database system is ready\n"
	server := httptest.NewServer(&fakeLoki{lines: map[string][]string{}})
	defer server.Close()
	svc.SetLokiURL(server.URL)

	logs, err := svc.SearchLogs(context.Background(), testOpsDB, LogSearch{Lines: 10})
	if err != nil || logs != "database system is ready\n" {
		t.Fatalf("logs = %q, err = %v", logs, err)
	}

	// Loki answered: a pod that cannot be read is no outage, just no lines.
	delete(mock.PodLogs, testOpsDBNS+"/ops-db-postgres-1")
	logs, err = svc.SearchLogs(context.Background(), testOpsDB, LogSearch{Lines: 10})
	if err != nil || logs != "" {
		t.Fatalf("logs = %q, err = %v", logs, err)
	}
}

// seedMySQLProject adds a MOCO project whose primary is instance 1.
func seedMySQLProject(t *testing.T, store interface {
	Create(*domain.DatabaseInstance) error
}, mock *k8s.MockClient) {
	t.Helper()
	if err := store.Create(&domain.DatabaseInstance{ProjectID: "my-a", OrgID: "org1", Namespace: "org1-my-a",
		DBType: domain.MySQL, Tier: domain.Free, Status: "ACTIVE", DeploymentMode: domain.ModeK8s}); err != nil {
		t.Fatal(err)
	}
	cluster := &unstructured.Unstructured{Object: map[string]interface{}{
		"metadata": map[string]interface{}{"name": "my-a-mysql", "namespace": "org1-my-a"},
		"status":   map[string]interface{}{"currentPrimaryIndex": int64(1)},
	}}
	mock.CRDs["org1-my-a/my-a-mysql"] = cluster
}

// EXC-653: a MySQL project's search reads the collector's stream of its own
// MOCO mysqld containers, in its own namespace.
func TestMySQLLogSearchReadsTheMysqldStream(t *testing.T) {
	svc, store, mock := setupOpsTest(t)
	seedMySQLProject(t, store, mock)
	loki := &fakeLoki{lines: map[string][]string{
		"org1-my-a": {"[ERROR] [MY-010584] Replica SQL: marker", "[System] ready for connections"},
		testOpsDBNS: {"ERROR: marker in a Postgres project"},
	}}
	server := httptest.NewServer(loki)
	defer server.Close()
	svc.SetLokiURL(server.URL)

	logs, err := svc.SearchLogs(context.Background(), "my-a", LogSearch{Lines: 100, Term: "MARKER", Since: 7 * 24 * time.Hour})
	if err != nil {
		t.Fatalf("SearchLogs: %v", err)
	}
	if logs != "[ERROR] [MY-010584] Replica SQL: marker\n" {
		t.Fatalf("logs = %q", logs)
	}
	want := `{namespace="org1-my-a",app_kubernetes_io_instance="my-a-mysql",container="mysqld"} |~ `
	if len(loki.queries) != 1 || !strings.HasPrefix(loki.queries[0], want) {
		t.Fatalf("queries = %q, want %s", loki.queries, want)
	}
}

// Without stored lines the live log of MOCO's current primary's mysqld answers.
func TestMySQLLogSearchFallsBackToThePrimarysMysqldLog(t *testing.T) {
	svc, store, mock := setupOpsTest(t)
	seedMySQLProject(t, store, mock)
	mock.PodLogs["org1-my-a/moco-my-a-mysql-1/mysqld"] = "[System] ready for connections\n[Warning] Aborted connection\n"
	mock.PodLogs["org1-my-a/moco-my-a-mysql-0/mysqld"] = "[Warning] from a replica\n"

	logs, err := svc.SearchLogs(context.Background(), "my-a", LogSearch{Lines: 50, Term: "aborted"})
	if err != nil {
		t.Fatalf("SearchLogs: %v", err)
	}
	if logs != "[Warning] Aborted connection\n" {
		t.Fatalf("logs = %q", logs)
	}
	assertNoExecIntoThePod(t, mock)
}

func TestMySQLLogSearchWithoutAClusterIsUnavailable(t *testing.T) {
	svc, store, mock := setupOpsTest(t)
	seedMySQLProject(t, store, mock)
	delete(mock.CRDs, "org1-my-a/my-a-mysql")

	if _, err := svc.SearchLogs(context.Background(), "my-a", LogSearch{Lines: 10}); !errors.Is(err, ErrLogsUnavailable) {
		t.Fatalf("err = %v, want ErrLogsUnavailable", err)
	}
}

// A single-host install has no Kubernetes client: the search answers that the
// logs are unavailable instead of calling a nil client.
func TestLogSearchOnASingleHostIsUnavailable(t *testing.T) {
	for _, engine := range []domain.DatabaseType{domain.PostgreSQL, domain.MySQL} {
		t.Run(string(engine), func(t *testing.T) {
			store, _ := storage.NewFileSystemStore(t.TempDir())
			if err := store.Create(&domain.DatabaseInstance{ProjectID: "host-a", OrgID: "org1", Namespace: "excalibase-host-a",
				DBType: engine, DeploymentMode: domain.ModeDocker, Status: "ACTIVE", Tier: domain.Free}); err != nil {
				t.Fatal(err)
			}
			svc := NewProvisioningService(store, provisioner.NewFactory(), nil)

			_, err := svc.SearchLogs(context.Background(), "host-a", LogSearch{Lines: 10})
			if !errors.Is(err, ErrLogsUnavailable) || !strings.Contains(err.Error(), "single host") {
				t.Fatalf("err = %v, want ErrLogsUnavailable naming the single host", err)
			}
		})
	}
}

// Only a single host whose monitoring is off is told to switch it on; any other
// refusal is the generic one.
func TestLogSearchRefusalsOtherThanMonitoringOffAreGeneric(t *testing.T) {
	cases := map[string]*domain.DatabaseInstance{
		"single host with no container": {ProjectID: "host-a", OrgID: "org1", DBType: domain.PostgreSQL, DeploymentMode: domain.ModeDocker, Status: "ACTIVE", Tier: domain.Free},
		"kubernetes row, no client":     {ProjectID: "host-a", OrgID: "org1", Namespace: "ns", DBType: domain.PostgreSQL, DeploymentMode: domain.ModeK8s, Status: "ACTIVE", Tier: domain.Free},
	}
	for name, inst := range cases {
		t.Run(name, func(t *testing.T) {
			store, _ := storage.NewFileSystemStore(t.TempDir())
			if err := store.Create(inst); err != nil {
				t.Fatal(err)
			}
			svc := NewProvisioningService(store, provisioner.NewFactory(), nil)

			_, err := svc.SearchLogs(context.Background(), "host-a", LogSearch{Lines: 10})
			if !errors.Is(err, ErrLogsUnavailable) || errors.Is(err, ErrLogsNotOffered) || strings.Contains(err.Error(), "host monitoring") {
				t.Fatalf("err = %v, want the generic ErrLogsUnavailable", err)
			}
		})
	}
}

// The live pod log asks for as many lines as Loki would: 1..5000 (more is cut to 5000), else 100.
func TestLogSearchClampsThePodLogTailLikeLoki(t *testing.T) {
	for _, tc := range []struct {
		asked int
		want  int64
	}{{0, 100}, {-5, 100}, {10000, 5000}, {5001, 5000}, {5000, 5000}, {1, 1}, {250, 250}} {
		t.Run(strconv.Itoa(tc.asked), func(t *testing.T) {
			svc, store, mock := setupOpsTest(t)
			seedMySQLProject(t, store, mock)
			mock.PodLogs[testOpsDBNS+"/"+testOpsDB+primaryPodSuffix] = "line\n"
			mock.PodLogs["org1-my-a/moco-my-a-mysql-1/mysqld"] = "line\n"

			for _, project := range []string{testOpsDB, "my-a"} {
				if _, err := svc.SearchLogs(context.Background(), project, LogSearch{Lines: tc.asked}); err != nil {
					t.Fatalf("SearchLogs(%s): %v", project, err)
				}
			}
			if len(mock.PodLogTailLines) != 2 || mock.PodLogTailLines[0] != tc.want || mock.PodLogTailLines[1] != tc.want {
				t.Fatalf("tail lines = %v, want %d for both engines", mock.PodLogTailLines, tc.want)
			}
		})
	}
}

// The live pod log is asked only for the searched window, so an agent is not
// shown a month-old error as today's (EXC-684).
func TestLogSearchPodLogIsLimitedToTheWindow(t *testing.T) {
	for _, tc := range []struct {
		name  string
		since time.Duration
		want  int64
	}{{"asked 6h", 6 * time.Hour, 6 * 3600}, {"default window", 0, 3600}} {
		for _, engine := range []string{"postgres", "mysql"} {
			t.Run(tc.name+" "+engine, func(t *testing.T) {
				svc, store, mock := setupOpsTest(t)
				seedMySQLProject(t, store, mock)
				project := testOpsDB
				mock.PodLogs[testOpsDBNS+"/"+testOpsDB+primaryPodSuffix] = "line\n"
				if engine == "mysql" {
					project = "my-a"
					mock.PodLogs["org1-my-a/moco-my-a-mysql-1/mysqld"] = "line\n"
				}
				if _, err := svc.SearchLogs(context.Background(), project, LogSearch{Lines: 10, Since: tc.since}); err != nil {
					t.Fatal(err)
				}
				if len(mock.PodLogSinceSeconds) != 1 || mock.PodLogSinceSeconds[0] != tc.want {
					t.Fatalf("since seconds = %v, want %d", mock.PodLogSinceSeconds, tc.want)
				}
				if engine == "mysql" && !strings.Contains(strings.Join(mock.Calls, " "), "moco-my-a-mysql-1") {
					t.Errorf("the MySQL primary was not read: %v", mock.Calls)
				}
			})
		}
	}
}
