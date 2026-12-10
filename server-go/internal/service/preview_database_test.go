package service

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apppreviews"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/pgroles"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// EXC-660: a preview that may read the project's database gets a login of its own, never the owner's or the app's.

const testPreviewDatabaseID = "0b7f2c1e-9a4d-4f6b-8c3a-1d2e3f4a5b6c"

func previewDatabaseHarness(t *testing.T) (*rotationHarness, *PreviewDatabase) {
	t.Helper()
	h := newRotationHarness(t)
	h.seedPreSchedulerCluster(t)
	h.vault.data[vaultCredentialPath(rotProject, roleReader)] = map[string]string{
		"host": "db.internal", "port": "5432", "database": "app",
		"username": roleReader, "password": testutil.FixturePassword(roleReader),
	}
	return h, NewPreviewDatabase(h.svc, nil)
}

func TestPreviewDatabaseGrant_MakesALoginOfItsOwnAndReturnsItsURL(t *testing.T) {
	h, access := previewDatabaseHarness(t)
	address, err := access.Grant(context.Background(), rotProject, testPreviewDatabaseID)
	if err != nil {
		t.Fatalf("Grant: %v", err)
	}
	parsed, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	password, _ := parsed.User.Password()
	if parsed.User.Username() != "excalibase_preview_0b7f2c1e9a4d4f6b8c3a1d2e3f4a5b6c" || parsed.Host != "db.internal:5432" ||
		parsed.Path != "/app" || parsed.Query().Get("sslmode") != "require" || len(password) < 32 {
		t.Fatalf("URL %s", strings.Replace(address, password, "<password>", 1))
	}
	sql := strings.Join(h.kube.ExecStdin, "\n")
	if !strings.Contains(sql, "WITH INHERIT TRUE, SET FALSE") || !strings.Contains(sql, "default_transaction_read_only = on") {
		t.Fatalf("the login is not a read-only member of the reader:\n%s", sql)
	}
	owner, app := testutil.FixturePassword(rotOwner), testutil.FixturePassword(roleApp)
	assertNoPassword(t, "the role SQL", sql, map[string]string{"the preview": password, "the owner": owner, "the app": app})
	for _, never := range []string{rotOwner, roleApp} {
		if strings.Contains(address, never) {
			t.Errorf("the URL names %s", never)
		}
	}
}

func TestPreviewDatabaseGrant_EachGrantIsANewPassword(t *testing.T) {
	_, access := previewDatabaseHarness(t)
	first, err := access.Grant(context.Background(), rotProject, testPreviewDatabaseID)
	if err != nil {
		t.Fatal(err)
	}
	second, err := access.Grant(context.Background(), rotProject, testPreviewDatabaseID)
	if err != nil || first == second {
		t.Fatalf("a second grant gave the same URL: %v", err)
	}
}

func TestPreviewDatabaseGrant_RefusesWhatIsNotAPreviewID(t *testing.T) {
	h, access := previewDatabaseHarness(t)
	if _, err := access.Grant(context.Background(), rotProject, "x'; DROP ROLE postgres; --"); err == nil {
		t.Fatal("a role was made from text that is no id")
	}
	if len(h.kube.ExecStdin) != 0 {
		t.Fatal("SQL ran")
	}
}

func TestPreviewDatabase_RefusesAProjectWithNoReaderAndSaysWhy(t *testing.T) {
	h, access := previewDatabaseHarness(t)
	delete(h.vault.data, vaultCredentialPath(rotProject, roleReader))
	var refusal *apppreviews.DatabaseRefusal
	if err := access.Supported(context.Background(), rotProject); !errors.As(err, &refusal) || !errors.Is(err, ErrPreviewDatabaseNoReader) {
		t.Fatalf("Supported = %v", err)
	}
	if _, err := access.Grant(context.Background(), rotProject, testPreviewDatabaseID); !errors.Is(err, ErrPreviewDatabaseNoReader) || len(h.kube.ExecStdin) != 0 {
		t.Fatalf("Grant = %v, SQL ran: %d", err, len(h.kube.ExecStdin))
	}
}

func TestPreviewDatabase_RefusesADatabaseThatIsNotPostgres(t *testing.T) {
	for name, change := range map[string]func(*domain.DatabaseInstance){
		"mysql":      func(inst *domain.DatabaseInstance) { inst.DBType = domain.MySQL },
		"documentdb": func(inst *domain.DatabaseInstance) { inst.DocumentDB = true },
	} {
		h, access := previewDatabaseHarness(t)
		inst, err := h.store.FindByProjectID(rotProject)
		if err != nil {
			t.Fatal(err)
		}
		change(inst)
		if err := h.store.Update(inst); err != nil {
			t.Fatal(err)
		}
		if err := access.Supported(context.Background(), rotProject); !errors.Is(err, ErrPreviewDatabaseEngine) {
			t.Errorf("%s: Supported = %v", name, err)
		}
		if _, err := access.Grant(context.Background(), rotProject, testPreviewDatabaseID); !errors.Is(err, ErrPreviewDatabaseEngine) || len(h.kube.ExecStdin) != 0 {
			t.Errorf("%s: Grant = %v, SQL ran: %d", name, err, len(h.kube.ExecStdin))
		}
	}
}

func TestPreviewDatabase_ADatabaseThatIsNotActiveIsUnreachable(t *testing.T) {
	h, access := previewDatabaseHarness(t)
	inst, _ := h.store.FindByProjectID(rotProject)
	inst.Status = "STOPPED"
	if err := h.store.Update(inst); err != nil {
		t.Fatal(err)
	}
	if _, err := access.Grant(context.Background(), rotProject, testPreviewDatabaseID); !errors.Is(err, apppreviews.ErrDatabaseUnreachable) {
		t.Fatalf("Grant = %v", err)
	}
	if err := access.Revoke(context.Background(), rotProject, testPreviewDatabaseID); !errors.Is(err, apppreviews.ErrDatabaseUnreachable) {
		t.Fatalf("Revoke = %v", err)
	}
	if len(h.kube.ExecStdin) != 0 {
		t.Fatal("SQL ran against a database that is not running")
	}
}

func TestPreviewDatabaseRevoke_DropsTheLoginAndFailsWhenTheSQLFails(t *testing.T) {
	h, access := previewDatabaseHarness(t)
	if err := access.Revoke(context.Background(), rotProject, testPreviewDatabaseID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	sql := strings.Join(h.kube.ExecStdin, "\n")
	if !strings.Contains(sql, "DROP ROLE") || !strings.Contains(sql, "pg_terminate_backend") {
		t.Fatalf("the login was not dropped:\n%s", sql)
	}
	h.kube.ExecAnswer = func([]string) (string, error) { return "", errors.New("boom") }
	if err := access.Revoke(context.Background(), rotProject, testPreviewDatabaseID); err == nil {
		t.Fatal("a login that could not be dropped was said to be gone")
	}
}

func TestPreviewDatabaseRevoke_AProjectWithNoPostgresDatabaseHoldsNoLogin(t *testing.T) {
	h, access := previewDatabaseHarness(t)
	inst, _ := h.store.FindByProjectID(rotProject)
	inst.DBType = domain.MySQL
	if err := h.store.Update(inst); err != nil {
		t.Fatal(err)
	}
	if err := access.Revoke(context.Background(), rotProject, testPreviewDatabaseID); err != nil || len(h.kube.ExecStdin) != 0 {
		t.Fatalf("Revoke = %v, SQL ran: %d", err, len(h.kube.ExecStdin))
	}
}

// A project read that failed says nothing about the login: it stays pending, never reported as gone.
func TestPreviewDatabaseRevoke_AFailedProjectReadKeepsTheLoginPending(t *testing.T) {
	h, access := previewDatabaseHarness(t)
	h.svc.store = &replicaStoreSpy{InstanceStore: h.store, failFind: rotProject, findErr: errors.New("store timeout")}
	if err := access.Revoke(context.Background(), rotProject, testPreviewDatabaseID); err == nil {
		t.Fatal("a login that could not be looked for was said to be gone")
	}
	if len(h.kube.ExecStdin) != 0 {
		t.Fatal("SQL ran")
	}
}

// A project that is gone took its database and every login in it.
func TestPreviewDatabaseRevoke_AProjectThatIsGoneHoldsNoLogin(t *testing.T) {
	h, access := previewDatabaseHarness(t)
	h.svc.store = &replicaStoreSpy{InstanceStore: h.store, hide: rotProject}
	if err := access.Revoke(context.Background(), rotProject, testPreviewDatabaseID); err != nil {
		t.Fatalf("Revoke = %v", err)
	}
}

// Previews' logins are members of the reader, so the cluster must keep the reader's group to the project's database
// before any login exists: the lines are put right, in the group form, ahead of the role SQL.
func TestPreviewDatabaseGrant_KeepsTheReadersGroupToTheProjectDatabaseFirst(t *testing.T) {
	h, access := previewDatabaseHarness(t)
	if _, err := access.Grant(context.Background(), rotProject, testPreviewDatabaseID); err != nil {
		t.Fatalf("Grant: %v", err)
	}
	hba := strings.Join(h.clusterHBA(t), "\n")
	if !strings.Contains(hba, "app +excalibase_reader all scram-sha-256") || !strings.Contains(hba, "host all +excalibase_reader all reject") {
		t.Fatalf("the cluster does not fence the reader's group:\n%s", hba)
	}
}

func TestPreviewDatabaseGrant_ARefusalToFenceTheClusterMakesNoLogin(t *testing.T) {
	h, access := previewDatabaseHarness(t)
	h.kube.CRDs[rotNamespace+"/"+rotProject+postgresClusterSuffix] = &unstructured.Unstructured{Object: map[string]interface{}{}}
	if _, err := access.Grant(context.Background(), rotProject, testPreviewDatabaseID); err == nil {
		t.Fatal("a login was made on a cluster whose pg_hba could not be fenced")
	}
	if len(h.kube.ExecStdin) != 0 {
		t.Fatal("the role SQL ran")
	}
}

func TestPreviewDatabaseGrant_OnASingleHostPutsTheGroupLinesFirstInPgHba(t *testing.T) {
	h, access := previewDatabaseHarness(t)
	docker := newRecordingDocker()
	docker.answer = func(string, []string) (string, error) { return pgroles.RoleSQLDoneMarker, nil }
	h.svc.dockerClient = docker
	if _, err := access.Grant(context.Background(), rotProject, testPreviewDatabaseID); err != nil {
		t.Fatalf("Grant: %v", err)
	}
	if len(docker.stdin) < 2 {
		t.Fatalf("scripts run: %d", len(docker.stdin))
	}
	fence, roleSQL := string(docker.stdin[0].body), string(docker.stdin[len(docker.stdin)-1].body)
	if !strings.Contains(fence, "app +excalibase_reader all scram-sha-256") || !strings.Contains(fence, "host all +excalibase_reader all reject") || strings.Contains(fence, "CREATE ROLE") {
		t.Fatalf("the first script does not fence the group:\n%s", fence)
	}
	if !strings.Contains(roleSQL, "CREATE ROLE") {
		t.Fatalf("the last script does not make the login:\n%s", roleSQL)
	}
}

// A preview runs code from a pull request. With a standby the URL points at it, so no write can be made through it
// whatever the session sets; without one the primary is read through grants alone.
func setClusterCopies(t *testing.T, h *rotationHarness, copies int64) {
	t.Helper()
	cluster := h.kube.CRDs[rotNamespace+"/"+rotProject+postgresClusterSuffix]
	if err := unstructured.SetNestedField(cluster.Object, copies, "spec", "instances"); err != nil {
		t.Fatal(err)
	}
}

func TestPreviewDatabaseGrant_ReadsFromTheStandbyWhenTheClusterHasOne(t *testing.T) {
	h, access := previewDatabaseHarness(t)
	setClusterCopies(t, h, 2)
	address, err := access.Grant(context.Background(), rotProject, testPreviewDatabaseID)
	if err != nil {
		t.Fatalf("Grant: %v", err)
	}
	parsed, _ := url.Parse(address)
	inst, _ := h.store.FindByProjectID(rotProject)
	want := inst.Infra.PostgresService("ro") + "." + inst.Namespace + ".svc.cluster.local:5432"
	if parsed.Host != want {
		t.Fatalf("host %s, want the standby service %s", parsed.Host, want)
	}
}

func TestPreviewDatabaseGrant_ReadsFromThePrimaryWhenThereIsOneCopy(t *testing.T) {
	for _, copies := range []int64{0, 1} {
		h, access := previewDatabaseHarness(t)
		setClusterCopies(t, h, copies)
		address, err := access.Grant(context.Background(), rotProject, testPreviewDatabaseID)
		if err != nil {
			t.Fatalf("Grant: %v", err)
		}
		if parsed, _ := url.Parse(address); parsed.Host != "db.internal:5432" {
			t.Errorf("%d copies: host %s", copies, parsed.Host)
		}
	}
}
