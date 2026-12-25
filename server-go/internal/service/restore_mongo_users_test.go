package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/pgroles"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func mongoRestoreHarness(t *testing.T) (*rotationHarness, *domain.DatabaseInstance) {
	t.Helper()
	h, inst := accessHarness(t, &fakeRevocations{}, "")
	inst.DocumentDB = true
	inst.DeploymentMode = domain.ModeDocker
	inst.Namespace = "excalibase-" + rotProject + "-postgres"
	h.vault.data[mongoUserVaultPath(rotProject, "reporting")] = map[string]string{"username": "reporting", "role": "read", "password": "pw-on-record"}
	return h, inst
}

func TestReapplyAccessSetsTheMongoUsersFromTheirRecords(t *testing.T) {
	h, inst := mongoRestoreHarness(t)
	engine := newHostEngine()
	h.svc.SetDockerClient(engine)
	if err := h.svc.ReapplyAccess(context.Background(), inst); err != nil {
		t.Fatalf("ReapplyAccess: %v", err)
	}
	batch := engine.stdin[len(engine.stdin)-1]
	for _, want := range []string{"ALTER ROLE", "DROP ROLE", "documentdb_readonly_role", hexOf("reporting"), "SCRAM-SHA-256"} {
		if want == "SCRAM-SHA-256" {
			want = hexOf(want)
		}
		if !strings.Contains(batch, want) {
			t.Errorf("the batch lacks %q:\n%s", want, batch)
		}
	}
	if strings.Contains(batch, "pw-on-record") || strings.Contains(batch, hexOf("pw-on-record")) {
		t.Error("the password itself is in the batch")
	}
}

func TestReapplyAccessFailsWhenTheMongoUsersCannotBeRead(t *testing.T) {
	for name, prepare := range map[string]func(*rotationHarness){
		"vault does not list": func(h *rotationHarness) { h.svc.SetVault(listFailing{h.vault}) },
		"no vault":            func(h *rotationHarness) { h.svc.SetVault(nil) },
		"record incomplete": func(h *rotationHarness) {
			delete(h.vault.data[mongoUserVaultPath(rotProject, "reporting")], "password")
		},
	} {
		t.Run(name, func(t *testing.T) {
			h, inst := mongoRestoreHarness(t)
			h.svc.SetDockerClient(newHostEngine())
			prepare(h)
			if err := h.svc.reapplyMongoUsers(context.Background(), inst); err == nil {
				t.Fatal("want an error")
			}
		})
	}
}

type listFailing struct{ *fakeVault }

func (listFailing) List(string) ([]string, error) { return nil, errors.New("vault is down") }

// On Kubernetes a user on record also needs its line in the cluster's peer map.
func TestReapplyMongoUsersMapsEachUserOnKubernetes(t *testing.T) {
	h, inst := mongoRestoreHarness(t)
	inst.DeploymentMode, inst.Namespace = domain.ModeK8s, rotNamespace
	cluster := h.kube.CRDs[rotNamespace+"/"+inst.Infra.PostgresCluster()]
	if err := unstructured.SetNestedStringSlice(cluster.Object, []string{"local postgres postgres"}, "spec", "postgresql", "pg_ident"); err != nil {
		t.Fatal(err)
	}
	h.kube.ExecAnswerStdin = func(stdin string) (string, error) {
		if strings.Contains(stdin, "pg_ident") {
			return "t\n", nil
		}
		return "mongo:reporting\n", nil
	}
	if err := h.svc.reapplyMongoUsers(context.Background(), inst); err != nil {
		t.Fatalf("reapplyMongoUsers: %v", err)
	}
	lines, _, err := unstructured.NestedStringSlice(h.kube.CRDs[rotNamespace+"/"+inst.Infra.PostgresCluster()].Object, "spec", "postgresql", "pg_ident")
	if err != nil || !slices.Contains(lines, "local postgres reporting") {
		t.Errorf("not mapped: %v %v", err, lines)
	}
}

// Records that cannot be read refuse the restore while the database is still there.
func TestHoldForInPlaceRestoreRefusesWhenTheMongoUsersCannotBeRead(t *testing.T) {
	h, inst := mongoRestoreHarness(t)
	if err := h.store.Update(inst); err != nil {
		t.Fatal(err)
	}
	h.svc.SetVault(listFailing{h.vault})
	_, _, err := h.svc.HoldForInPlaceRestore(context.Background(), rotProject)
	var public *InPlaceRestoreError
	if !errors.As(err, &public) || public.Public != RestoreNotStarted {
		t.Fatalf("got %v", err)
	}
}

// The platform's own logins live in the same group: they are never dropped, and each is put right from its record.
func TestReapplyAccessPutsThePlatformLoginsRight(t *testing.T) {
	h, inst := mongoRestoreHarness(t)
	h.vault.data[docBrowserVaultPath(rotProject)] = map[string]string{"username": DocBrowserLogin, "password": "browser-pw"}
	h.vault.data[documentRecordVaultPath(rotProject)] = documentRecord(documentTarget{}, domain.DocumentEngineLogin, "engine-pw", "[]")
	engine := newHostEngine()
	h.svc.SetDockerClient(engine)
	if err := h.svc.ReapplyAccess(context.Background(), inst); err != nil {
		t.Fatalf("ReapplyAccess: %v", err)
	}
	batch := engine.stdin[len(engine.stdin)-1]
	for _, login := range []string{DocBrowserLogin, domain.DocumentEngineLogin} {
		if !strings.Contains(batch, "n text := "+sqlTextLiteral(login)) {
			t.Errorf("%s is not put right:\n%s", login, batch)
		}
	}
	// The drop takes only names the customer's own create path accepts.
	for _, spared := range append(pgroles.ReservedPrefixes(), DocBrowserLogin, "root") {
		if !strings.Contains(batch, sqlTextLiteral(spared)) {
			t.Errorf("the drop does not spare %s", spared)
		}
	}
}

// A name on record that now belongs to an ordinary role gets no peer line.
func TestReapplyMongoUsersGivesAnOrdinaryRoleNoPeerLine(t *testing.T) {
	h, inst := mongoRestoreHarness(t)
	inst.DeploymentMode, inst.Namespace = domain.ModeK8s, rotNamespace
	cluster := h.kube.CRDs[rotNamespace+"/"+inst.Infra.PostgresCluster()]
	if err := unstructured.SetNestedStringSlice(cluster.Object, []string{"local postgres postgres"}, "spec", "postgresql", "pg_ident"); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.reapplyMongoUsers(context.Background(), inst); err != nil {
		t.Fatalf("reapplyMongoUsers: %v", err)
	}
	lines, _, err := unstructured.NestedStringSlice(h.kube.CRDs[rotNamespace+"/"+inst.Infra.PostgresCluster()].Object, "spec", "postgresql", "pg_ident")
	if err != nil || slices.Contains(lines, "local postgres reporting") {
		t.Errorf("mapped: %v %v", err, lines)
	}
}
