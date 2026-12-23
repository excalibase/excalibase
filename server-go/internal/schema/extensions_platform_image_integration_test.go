//go:build integration

package schema_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/schema"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sschema "k8s.io/apimachinery/pkg/runtime/schema"
)

// EXC-1083 end to end on the project image: the list, then every item on it
// through the same handler Studio calls, with the customer's login not a
// superuser and the platform path running real psql inside the container.

type customerPools struct{ app *sql.DB }

func (p customerPools) Open(context.Context, string) (*sql.DB, error)      { return p.app, nil }
func (p customerPools) OpenOwner(context.Context, string) (*sql.DB, error) { return p.app, nil }
func (p customerPools) OpenMySQL(context.Context, string, bool) (*sql.DB, error) {
	return nil, domain.ErrPostgresOnly
}
func (customerPools) KillMySQLQuery(context.Context, *sql.DB, int64) error { return nil }
func (customerPools) Evict(string)                                         {}
func (customerPools) ProjectStatusChanged(string, string)                  {}

type oneProject struct{ storage.InstanceStore }

func (oneProject) FindByProjectID(id string) (*domain.DatabaseInstance, error) {
	return &domain.DatabaseInstance{ProjectID: id, Namespace: "ns", DeploymentMode: domain.ModeK8s,
		Infra: domain.NewInfraNames(id)}, nil
}

// containerKube execs in the test's database container where a cluster would
// exec in the primary pod.
type containerKube struct {
	k8s.KubeClient
	container string
	execs     int
}

func (*containerKube) GetCRD(context.Context, k8sschema.GroupVersionResource, string, string) (*unstructured.Unstructured, error) {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"status": map[string]interface{}{"currentPrimary": "primary"}}}, nil
}

func (k *containerKube) ExecInPodStdin(ctx context.Context, _, _, _ string, cmd []string, stdin string) (string, error) {
	k.execs++
	command := exec.CommandContext(ctx, "docker", append([]string{"exec", "-i", "-u", "postgres", k.container}, cmd...)...)
	command.Stdin = strings.NewReader(stdin)
	out, err := command.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("exec: %w (%s)", err, out)
	}
	return string(out), nil
}

func TestEveryListedExtensionCanBeEnabledAndDisabledOnTheProjectImage(t *testing.T) {
	schema.RequireImageTests(t)
	for _, entry := range schema.MajorsUnderTest(t) {
		t.Run("postgres"+entry.Major, func(t *testing.T) {
			super := schema.StartImageForMajor(context.Background(), t, entry)
			router, kube, app := customerProject(t, super)

			listed := listExtensions(t, router)
			assertOffered(t, listed)
			assertRefusedWithoutExec(t, router, kube)
			enableAll(t, router, listed)
			// The control for the refusals: an allowed name does reach exec.
			if kube.execs != 2 {
				t.Errorf("%d execs after enabling everything, want 2 (vector, postgis)", kube.execs)
			}
			assertCustomerUses(t, app)
			assertInUseIsSaid(t, router, app)
			disableAll(t, router, listed)
			assertNothingLeft(t, super)
		})
	}
}

func assertOffered(t *testing.T, listed map[string]schema.ExtensionInfo) {
	t.Helper()
	t.Logf("listed: %v", slices.Sorted(maps.Keys(listed)))
	for _, want := range []string{"vector", "postgis", "pgcrypto", "citext"} {
		if _, ok := listed[want]; !ok {
			t.Errorf("%s is not listed", want)
		}
	}
	for _, unwanted := range []string{"dblink", "documentdb", "pg_cron", "earthdistance", "pg_stat_statements"} {
		if _, ok := listed[unwanted]; ok {
			t.Errorf("%s is listed", unwanted)
		}
	}
}

func assertNothingLeft(t *testing.T, super *sql.DB) {
	t.Helper()
	var left int
	if err := super.QueryRow(`SELECT count(*) FROM pg_extension WHERE extname <> 'plpgsql'`).Scan(&left); err != nil || left != 0 {
		t.Errorf("extensions left after disabling: %d, %v", left, err)
	}
}

// customerProject makes a login that owns nothing but may create in the
// database, and finds this test's container by the address the server reports.
func customerProject(t *testing.T, super *sql.DB) (chi.Router, *containerKube, *sql.DB) {
	t.Helper()
	for _, statement := range []string{
		`CREATE ROLE customer LOGIN PASSWORD 'customer'`,
		`GRANT CREATE ON DATABASE postgres TO customer`,
		`GRANT CREATE, USAGE ON SCHEMA public TO customer`,
	} {
		if _, err := super.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	var address string
	if err := super.QueryRow(`SELECT host(inet_server_addr())`).Scan(&address); err != nil {
		t.Fatal(err)
	}
	container := containerAt(t, address)
	out, err := exec.Command("docker", "port", container, "5432/tcp").Output()
	if err != nil {
		t.Fatal(err)
	}
	mapped := strings.Split(strings.TrimSpace(string(out)), "\n")[0]
	port := mapped[strings.LastIndex(mapped, ":")+1:]
	host := os.Getenv("TESTCONTAINERS_HOST_OVERRIDE")
	if host == "" {
		host = "localhost"
	}
	app, err := sql.Open("postgres", fmt.Sprintf("host=%s port=%s user=customer password=customer dbname=postgres sslmode=disable", host, port))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })
	// A new session each time: the database search_path reaches new ones only.
	app.SetMaxIdleConns(0)
	kube := &containerKube{container: container}
	h := handler.NewSchemaHandler(customerPools{app: app}, 30*time.Second)
	h.SetPlatformExtensions(service.NewProvisioningService(oneProject{}, nil, kube))
	router := chi.NewRouter()
	router.Route("/{projectId}", h.RoutesInner)
	return router, kube, app
}

func containerAt(t *testing.T, address string) string {
	t.Helper()
	ids, err := exec.Command("docker", "ps", "-q", "--filter", "label=org.testcontainers=true").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range strings.Fields(string(ids)) {
		out, err := exec.Command("docker", "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}", id).Output()
		if err == nil && strings.Contains(" "+string(out), " "+address+" ") {
			return id
		}
	}
	t.Fatalf("no test container at %s", address)
	return ""
}

func call(router chi.Router, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	return w
}

func listExtensions(t *testing.T, router chi.Router) map[string]schema.ExtensionInfo {
	t.Helper()
	w := call(router, http.MethodGet, "/p1/extensions", "")
	var exts []schema.ExtensionInfo
	if err := json.Unmarshal(w.Body.Bytes(), &exts); err != nil {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	byName := map[string]schema.ExtensionInfo{}
	for _, e := range exts {
		byName[e.Name] = e
	}
	return byName
}

func assertRefusedWithoutExec(t *testing.T, router chi.Router, kube *containerKube) {
	t.Helper()
	for _, name := range []string{"dblink", "file_fdw", "plpython3u", "pg_cron"} {
		if w := call(router, http.MethodPost, "/p1/extensions", `{"name":"`+name+`"}`); w.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d: %s", name, w.Code, w.Body.String())
		}
	}
	if kube.execs != 0 {
		t.Errorf("%d execs for refused names", kube.execs)
	}
}

func enableAll(t *testing.T, router chi.Router, listed map[string]schema.ExtensionInfo) {
	t.Helper()
	for name, e := range listed {
		if e.InstalledVersion != nil {
			continue
		}
		if w := call(router, http.MethodPost, "/p1/extensions", `{"name":"`+name+`"}`); w.Code != http.StatusCreated {
			t.Errorf("enable %s: status %d: %s", name, w.Code, w.Body.String())
		}
	}
}

func assertCustomerUses(t *testing.T, app *sql.DB) {
	t.Helper()
	for _, statement := range []string{
		`CREATE TABLE places (v vector(3), g geometry(Point, 4326))`,
		`INSERT INTO places VALUES ('[1,2,3]', ST_SetSRID(ST_MakePoint(1, 2), 4326))`,
		`SELECT v <-> '[3,2,1]', ST_Transform(g, 3857) FROM places`,
		`DROP TABLE places`,
	} {
		if _, err := app.Exec(statement); err != nil {
			t.Errorf("%s: %v", statement, err)
		}
	}
}

func assertInUseIsSaid(t *testing.T, router chi.Router, app *sql.DB) {
	t.Helper()
	if _, err := app.Exec(`CREATE TABLE kept (v vector(3))`); err != nil {
		t.Fatal(err)
	}
	if w := call(router, http.MethodDelete, "/p1/extensions/vector", ""); w.Code != http.StatusConflict {
		t.Errorf("drop vector in use: status %d: %s", w.Code, w.Body.String())
	}
}

func disableAll(t *testing.T, router chi.Router, listed map[string]schema.ExtensionInfo) {
	t.Helper()
	now := listExtensions(t, router)
	for name := range listed {
		e := now[name]
		if e.InstalledVersion == nil || name == "plpgsql" {
			continue
		}
		if !e.CanDisable {
			t.Errorf("%s: canDisable false after enabling it", name)
		}
		if w := call(router, http.MethodDelete, "/p1/extensions/"+name+"?cascade=true", ""); w.Code != http.StatusOK {
			t.Errorf("disable %s: status %d: %s", name, w.Code, w.Body.String())
		}
	}
}
