package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

// EXC-955: a project made before the read-only login existed gets one on request.

func readerBackfillHarness(t *testing.T) *rotationHarness {
	t.Helper()
	h := newRotationHarness(t)
	h.seedPreSchedulerCluster(t)
	h.svc.SetFeatures(features.NewStatic(features.DBHA, features.DBReadRole))
	h.vault.data[rotSchedulerCurrent] = map[string]string{"host": "h.local", "port": "5432", "database": "app",
		"username": roleScheduler, "password": testutil.FixturePassword(roleScheduler)}
	return h
}

func TestCreateReaderLogin_CreatesFilesAndAdmitsTheLoginOnce(t *testing.T) {
	h := readerBackfillHarness(t)
	login, err := h.svc.CreateReaderLogin(context.Background(), rotProject)
	if err != nil {
		t.Fatalf("CreateReaderLogin: %v", err)
	}
	record := h.vault.data[vaultCredentialPath(rotProject, roleReader)]
	if login.Username != roleReader || len(login.Password) < 32 || record["password"] != login.Password || record["username"] != roleReader {
		t.Fatalf("login %+v, record %v", login, record)
	}
	sql := strings.Join(h.kube.ExecStdin, "\n")
	assertSetsVerifierOf(t, sql, roleReader, login.Password)
	assertNoPassword(t, "the role SQL", sql, map[string]string{roleReader: login.Password})
	hba := strings.Join(h.clusterHBA(t), "\n")
	if !strings.Contains(hba, "+excalibase_reader all scram-sha-256") || !strings.Contains(hba, "host all +excalibase_reader all reject") {
		t.Errorf("the cluster does not admit the reader: %s", hba)
	}
	if _, err := h.svc.CreateReaderLogin(context.Background(), rotProject); !errors.Is(err, ErrReaderLoginExists) {
		t.Errorf("second call = %v, want ErrReaderLoginExists", err)
	}
	if h.vault.data[vaultCredentialPath(rotProject, roleReader)]["password"] != login.Password {
		t.Error("a second call replaced the filed password")
	}
}

func TestCreateReaderLogin_RefusedWhileTheFeatureIsOff(t *testing.T) {
	h := newRotationHarness(t)
	h.seedPreSchedulerCluster(t)
	if _, err := h.svc.CreateReaderLogin(context.Background(), rotProject); !errors.Is(err, ErrReaderLoginOff) {
		t.Fatalf("err = %v, want ErrReaderLoginOff", err)
	}
	if _, filed := h.vault.data[vaultCredentialPath(rotProject, roleReader)]; filed || len(h.kube.ExecStdin) != 0 {
		t.Error("a refused call changed something")
	}
}

func TestCreateReaderLogin_ASQLFailureFilesNothing(t *testing.T) {
	h := readerBackfillHarness(t)
	h.kube.ExecAnswer = func([]string) (string, error) { return "", errors.New("boom: secret detail") }
	_, err := h.svc.CreateReaderLogin(context.Background(), rotProject)
	if err == nil || !strings.Contains(err.Error(), "create the read-only login") {
		t.Fatalf("err = %v", err)
	}
	if _, filed := h.vault.data[vaultCredentialPath(rotProject, roleReader)]; filed {
		t.Error("a login that was not created was filed")
	}
}

func TestCreateReaderLogin_MySQLCreatesTheReaderUser(t *testing.T) {
	svc, store, mock := setupMySQLTest(t)
	inst := provisionMySQL(t, svc, store, "")
	svc.SetFeatures(features.NewStatic(features.DBHA, features.DBReadRole))
	before := len(mock.ExecStdin)
	login, err := svc.CreateReaderLogin(context.Background(), inst.ProjectID)
	if err != nil {
		t.Fatalf("CreateReaderLogin: %v", err)
	}
	record, _ := svc.vault.Get(vaultCredentialPath(inst.ProjectID, roleReader))
	if record["password"] != login.Password || record["sslrootcert"] == "" {
		t.Fatalf("record %v", record)
	}
	if !strings.Contains(strings.Join(mock.ExecStdin[before:], "\n"), "excalibase_reader") {
		t.Error("the reader user was not created")
	}
	if _, err := svc.CreateReaderLogin(context.Background(), inst.ProjectID); !errors.Is(err, ErrReaderLoginExists) {
		t.Errorf("second call = %v", err)
	}
}

// Without its scheduler login the project's roles are mid-reconcile: nothing is created.
func TestCreateReaderLogin_WaitsForTheRoleReconcile(t *testing.T) {
	h := newRotationHarness(t)
	h.seedPreSchedulerCluster(t)
	h.svc.SetFeatures(features.NewStatic(features.DBHA, features.DBReadRole))
	if _, err := h.svc.CreateReaderLogin(context.Background(), rotProject); !errors.Is(err, ErrReaderLoginRolesPending) {
		t.Fatalf("err = %v, want ErrReaderLoginRolesPending", err)
	}
	if len(h.kube.ExecStdin) != 0 {
		t.Error("SQL ran for a project whose roles are pending")
	}
}

// Choosing copies is the flag the route is mounted behind; the service refuses without it too.
func TestCreateReaderLogin_RefusedWithoutHighAvailability(t *testing.T) {
	h := readerBackfillHarness(t)
	h.svc.SetFeatures(features.NewStatic(features.DBReadRole))
	if _, err := h.svc.CreateReaderLogin(context.Background(), rotProject); !errors.Is(err, ErrReaderLoginOff) {
		t.Fatalf("err = %v, want ErrReaderLoginOff", err)
	}
}

// A cluster that cannot take the pg_hba line is not given a login: no SQL runs and nothing is filed.
func TestCreateReaderLogin_AClusterUpdateFailureRunsNothing(t *testing.T) {
	h := readerBackfillHarness(t)
	h.kube.UpdateCRDError = errors.New("conflict forever")
	if _, err := h.svc.CreateReaderLogin(context.Background(), rotProject); err == nil {
		t.Fatal("a login was reported created on a cluster that refused the change")
	}
	if _, filed := h.vault.data[vaultCredentialPath(rotProject, roleReader)]; filed || len(h.kube.ExecStdin) != 0 {
		t.Error("a refused cluster change left SQL or a filed login behind")
	}
}

// The role exists but could not be filed: the call fails, and a retry gives a new password and files it.
func TestCreateReaderLogin_AFilingFailureCanBeRetried(t *testing.T) {
	h := readerBackfillHarness(t)
	h.svc.SetVault(failingPutVault{h.vault})
	if _, err := h.svc.CreateReaderLogin(context.Background(), rotProject); err == nil || !strings.Contains(err.Error(), "file the read-only login") {
		t.Fatalf("err = %v", err)
	}
	h.svc.SetVault(h.vault)
	login, err := h.svc.CreateReaderLogin(context.Background(), rotProject)
	if err != nil || h.vault.data[vaultCredentialPath(rotProject, roleReader)]["password"] != login.Password {
		t.Fatalf("retry: %v, filed %v", err, h.vault.data[vaultCredentialPath(rotProject, roleReader)])
	}
}

// Studio is offered the login only while it is on and the project has none.
func TestReadLoginOffered(t *testing.T) {
	h := readerBackfillHarness(t)
	ctx := context.Background()
	if !h.svc.readLoginOffered(ctx, rotProject) {
		t.Fatal("not offered for a project without a login")
	}
	if _, err := h.svc.CreateReaderLogin(ctx, rotProject); err != nil {
		t.Fatal(err)
	}
	if h.svc.readLoginOffered(ctx, rotProject) {
		t.Error("offered for a project that has the login")
	}
	h.svc.SetFeatures(features.NewStatic(features.DBReadRole))
	if h.svc.readLoginOffered(ctx, "other") {
		t.Error("offered while choosing copies is off")
	}
}

func TestCreateReaderLogin_ADatabaseWithoutStoredNamesIsRefusedNotPanicked(t *testing.T) {
	h := readerBackfillHarness(t)
	nameless := &domain.DatabaseInstance{ProjectID: rotProject, Namespace: "ns"}
	err := h.svc.createPostgresReader(context.Background(), nameless, "pw")
	if err == nil || !strings.Contains(err.Error(), rotProject) {
		t.Fatalf("err = %v, want a refusal naming the project", err)
	}
	if len(h.kube.ExecStdin) != 0 {
		t.Error("a nameless database ran role SQL")
	}
}
