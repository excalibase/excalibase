package service

import (
	"context"
	"github.com/excalibase/provisioning-poc/internal/config"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-930: the engine serves a DocumentDB project from a vault record of its
// own. These tests pin what provisioning files, for which projects, and that
// nothing is made while the feature is off.

const ordersCollection = `[{"name":"orders","fields":{"owner":"string"}}]`

func (h *docBrowserHarness) withEngine() *docBrowserHarness {
	h.svc.SetFeatures(features.NewStatic(features.DocumentDBEngine))
	return h
}

func (h *docBrowserHarness) engineRecord() (map[string]string, error) {
	return h.vault.Get(documentRecordVaultPath(documentDBProject().ProjectID))
}

func clusterCAText() string { return string(k8s.MockClusterCA()["ca.crt"]) }

func TestTheEngineIsServedTheDocumentRecordOnlyWhileTheFeatureIsOn(t *testing.T) {
	off := newDocBrowserHarness(t)
	if err := off.enable(t); err != nil {
		t.Fatal(err)
	}
	if _, err := off.engineRecord(); err == nil {
		t.Error("a record was filed while the feature is off")
	}
	if slices.Contains(decodedLiterals(strings.Join(off.kube.ExecStdin, "\n")), domain.DocumentEngineLogin) {
		t.Error("an engine login was created while the feature is off")
	}
	on := newDocBrowserHarness(t).withEngine()
	if err := on.enable(t); err != nil {
		t.Fatal(err)
	}
	if _, err := on.engineRecord(); err != nil {
		t.Errorf("no record filed with the feature on: %v", err)
	}
}

func TestANewDocumentDBProjectGetsTheEngineRecord(t *testing.T) {
	h := newDocBrowserHarness(t).withEngine()
	if err := h.enable(t); err != nil {
		t.Fatalf("enableDocumentDB: %v", err)
	}
	record, err := h.engineRecord()
	if err != nil {
		t.Fatalf("no record: %v", err)
	}
	inst := documentDBProject()
	want := map[string]string{
		"engine": "documentdb", "tls": "required", "port": "10260", "database": inst.DatabaseName,
		"host": k8s.DocumentDBServiceHost(inst.ProjectID, inst.Namespace), "username": domain.DocumentEngineLogin,
		"sslrootcert": clusterCAText(), "collections": "[]",
	}
	for key, value := range want {
		if record[key] != value {
			t.Errorf("%s = %q, want %q", key, record[key], value)
		}
	}
	if len(record["password"]) != mongoUserPasswordLength {
		t.Errorf("password length %d", len(record["password"]))
	}
	for _, forbidden := range []string{"permissions", "policies", "columnPolicies", "openCollections", "uri"} {
		if _, has := record[forbidden]; has {
			t.Errorf("the record carries %s, which the engine refuses", forbidden)
		}
	}
	if record["password"] == mustPassword(t, h, docBrowserVaultPath(inst.ProjectID)) {
		t.Error("the engine shares the document browser's password")
	}
}

func mustPassword(t *testing.T, h *docBrowserHarness, path string) string {
	t.Helper()
	record, err := h.vault.Get(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return record["password"]
}

func TestTheEngineLoginIsAMongoUserOfItsOwnClusterWithTheGatewayServiceBehindIt(t *testing.T) {
	h := newDocBrowserHarness(t).withEngine()
	if err := h.enable(t); err != nil {
		t.Fatal(err)
	}
	sql := strings.Join(h.kube.ExecStdin, "\n")
	if !slices.Contains(decodedLiterals(sql), domain.DocumentEngineLogin) || !strings.Contains(sql, "excalibase_mongo_users") {
		t.Fatalf("no Mongo user statement for the engine login: %q", sql)
	}
	record, _ := h.engineRecord()
	if strings.Contains(sql, record["password"]) {
		t.Error("the engine password itself reached the database")
	}
	if !slices.Contains(h.peerLines(t), "local postgres "+domain.DocumentEngineLogin) {
		t.Errorf("the engine login is not peer-mapped: %q", h.peerLines(t))
	}
	inst := documentDBProject()
	if !slices.Contains(h.kube.Calls, "EnsureDocumentDBService:"+inst.Namespace+"/"+inst.ProjectID) {
		t.Error("the gateway Service the record names was not ensured")
	}
}

func TestTheEngineRecordIsFiledBesideThePostgresLoginsNotOverThem(t *testing.T) {
	path := documentRecordVaultPath("proj-x")
	if path != "projects/proj-x/credentials/excalibase_document" {
		t.Errorf("path %s", path)
	}
	if path == vaultCredentialPath("proj-x", roleApp) || strings.HasPrefix(path, mongoUserVaultPrefix("proj-x")) {
		t.Error("the record collides with the Postgres record or a customer's Mongo users")
	}
	if !slices.Contains(databaseLoginRoles, domain.DocumentRecordCredential) {
		t.Error("deleting a project's logins would leave the record behind")
	}
}

func TestRegistrationUndoesTheEngineRecordOnFailure(t *testing.T) {
	h := newDocBrowserHarness(t).withEngine()
	pc := idleContext()
	if err := h.svc.enableDocumentDB(context.Background(), documentDBProject(), pc); err != nil {
		t.Fatal(err)
	}
	pc.Rollback(context.Background())
	if _, err := h.engineRecord(); err == nil {
		t.Error("a rolled-back registration left the engine record filed")
	}
}

func TestAProjectWhoseGatewayCAIsMissingIsRegisteredWithoutARecordForTheSyncToMake(t *testing.T) {
	h := newDocBrowserHarness(t).withEngine()
	h.kube.NoClusterCA = true
	if err := h.enable(t); err != nil {
		t.Fatalf("a gateway that is not ready failed the project: %v", err)
	}
	if _, err := h.engineRecord(); err == nil {
		t.Error("a record without a CA was filed")
	}
	if slices.Contains(decodedLiterals(strings.Join(h.kube.ExecStdin, "\n")), domain.DocumentEngineLogin) {
		t.Error("an engine login was made for a record that cannot be filed")
	}
}

func TestTheEngineLoginIsDroppedWhenItsRecordCannotBeFiled(t *testing.T) {
	h := newDocBrowserHarness(t).withEngine()
	inst := documentDBProject()
	// The browser login files first; only the engine's record fails.
	h.vault.failPath = documentRecordVaultPath(inst.ProjectID)
	if err := h.enable(t); err != nil {
		t.Fatalf("a record that cannot be filed failed the project: %v", err)
	}
	if _, err := h.engineRecord(); err == nil {
		t.Fatal("a record that cannot be filed was reported filed")
	}
	last := h.kube.ExecStdin[len(h.kube.ExecStdin)-1]
	if !strings.Contains(last, "DROP ROLE") || strings.Contains(last, "CREATE ROLE") || !slices.Contains(decodedLiterals(last), domain.DocumentEngineLogin) {
		t.Errorf("the last statement does not take the engine login back: %s", last)
	}
}

func TestASingleHostProjectGetsTheEngineRecordFromItsGateway(t *testing.T) {
	h := newSingleHostHarness(t)
	h.svc.SetFeatures(features.NewStatic(features.DocumentDBEngine))
	inst := singleHostDocumentDBProject()
	inst.Host = singleHostContainer
	h.docker.served = map[string][]byte{provisioner.DocumentDBGatewayName(inst.ProjectID) + ":" + provisioner.DocumentDBGatewayCAPath: k8s.MockClusterCA()["ca.crt"]}
	if err := h.svc.enableDocumentDB(context.Background(), inst, idleContext()); err != nil {
		t.Fatalf("enableDocumentDB: %v", err)
	}
	record, err := h.vault.Get(documentRecordVaultPath(inst.ProjectID))
	if err != nil {
		t.Fatalf("no record: %v", err)
	}
	if record["host"] != singleHostContainer || record["port"] != "10260" || record["engine"] != "documentdb" ||
		record["sslrootcert"] != clusterCAText() || record["username"] != domain.DocumentEngineLogin {
		t.Errorf("record = %v", redactPassword(record))
	}
	if !slices.Contains(decodedLiterals(h.stdinIn(singleHostContainer)), domain.DocumentEngineLogin) {
		t.Error("the engine login was not made in the database container")
	}
}

func TestASingleHostProjectWithNoGatewayCAIsRefused(t *testing.T) {
	h := newSingleHostHarness(t)
	h.svc.SetFeatures(features.NewStatic(features.DocumentDBEngine))
	inst := singleHostDocumentDBProject()
	if err := h.svc.enableDocumentDB(context.Background(), inst, idleContext()); err != nil {
		t.Fatalf("err = %v", err)
	}
	if _, err := h.vault.Get(documentRecordVaultPath(inst.ProjectID)); err == nil {
		t.Error("a record without a CA was filed")
	}
}

// The engine login is granted the Mongo users group and documentdb_admin_role
// and nothing else. Spiked on the pinned extension (v0.117-0): documentdb_admin_role
// is the only role that can create a collection or write one, documentdb_readwrite_role
// alone is refused on the catalog and every data table, and the engine writes.
func TestTheEngineLoginIsGrantedExactlyTheGroupAndTheAdminRole(t *testing.T) {
	h := newDocBrowserHarness(t).withEngine()
	if err := h.enable(t); err != nil {
		t.Fatal(err)
	}
	creating := ""
	for _, statement := range h.kube.ExecStdin {
		if strings.Contains(statement, "CREATE ROLE") && slices.Contains(decodedLiterals(statement), domain.DocumentEngineLogin) {
			creating = statement
		}
	}
	if creating == "" {
		t.Fatal("the engine login was not created")
	}
	var granted []string
	for _, match := range regexp.MustCompile(`'GRANT %I TO %I', '([a-z_]+)'`).FindAllStringSubmatch(creating, -1) {
		granted = append(granted, match[1])
	}
	want := []string{config.DocumentDBMongoUsersGroup, config.DocumentDBExtension + "_admin_role"}
	if !slices.Equal(granted, want) {
		t.Errorf("the engine login is granted %v, want exactly %v", granted, want)
	}
	for _, attribute := range []string{"SUPERUSER", "CREATEROLE", "CREATEDB", "REPLICATION", "BYPASSRLS", "ALTER ROLE"} {
		if strings.Contains(creating, attribute) {
			t.Errorf("the engine login's creation carries %s", attribute)
		}
	}
	if strings.Count(creating, "CREATE ROLE") != 1 || strings.Count(creating, "GRANT") != len(want) {
		t.Errorf("the engine login is made with other statements than one CREATE ROLE and %d grants", len(want))
	}
}
