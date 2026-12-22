package service

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// ADR 0041 decision 6: a MySQL project's backups run on its plan's schedule
// with a temporary credential for MOCO's prefix of it, never the platform key.
func TestMySQLProjectBacksUpWithItsOwnPrefixCredential(t *testing.T) {
	svc, store, mock := setupMySQLTest(t)
	withPlatformBackupKey(t, svc)
	minter := &recordingMinter{}
	svc.SetBackupCredentials(newTestIssuer(t, minter, newFakeObjectDeleter()))
	inst := provisionMySQL(t, svc, store, "")

	if leaked := secretsHolding(mock, platformKeySecret); len(leaked) != 0 {
		t.Fatalf("the platform key reached %v", leaked)
	}
	prefix := k8s.MOCOBackupPrefix(inst.Namespace, inst.Infra)
	data := projectSecret(t, mock, inst.Namespace, k8s.MySQLBackupAccessName)
	if string(data["AWS_ACCESS_KEY_ID"]) != "tmp-"+prefix {
		t.Errorf("credential minted for %q, want %q", data["AWS_ACCESS_KEY_ID"], prefix)
	}
	policy, ok := mock.CRDs[inst.Namespace+"/"+k8s.MySQLBackupPolicyName(inst.Infra)]
	if !ok {
		t.Fatal("no BackupPolicy")
	}
	if schedule, _, _ := unstructured.NestedString(policy.Object, "spec", "schedule"); schedule != config.DefaultBackupSchedule {
		t.Errorf("Free schedule %q", schedule)
	}
}

func TestStandardMySQLProjectIsBackedUpOnceADay(t *testing.T) {
	svc, store, mock := setupMySQLTest(t)
	setOrgTier(svc, "org1", domain.Standard)
	inst := provisionMySQL(t, svc, store, "")
	if inst.BackupSchedule != config.DefaultBackupSchedule {
		t.Errorf("recorded schedule %q", inst.BackupSchedule)
	}
	policy := mock.CRDs[inst.Namespace+"/"+k8s.MySQLBackupPolicyName(inst.Infra)]
	if schedule, _, _ := unstructured.NestedString(policy.Object, "spec", "schedule"); schedule != config.DefaultBackupSchedule {
		t.Errorf("Standard schedule %q", schedule)
	}
}

// A plan change keeps the one daily schedule (EXC-1084: every plan alike).
func TestMySQLPlanChangeKeepsTheDailyBackupSchedule(t *testing.T) {
	svc, store, mock := setupMySQLTest(t)
	inst := provisionMySQL(t, svc, store, "")
	setOrgTier(svc, "org1", domain.Standard)
	if err := svc.ApplyOrgTier(context.Background(), inst.ProjectID, domain.Standard, AcceptRestart); err != nil {
		t.Fatalf("ApplyOrgTier: %v", err)
	}
	policy := mock.CRDs[inst.Namespace+"/"+k8s.MySQLBackupPolicyName(inst.Infra)]
	if schedule, _, _ := unstructured.NestedString(policy.Object, "spec", "schedule"); schedule != config.DefaultBackupSchedule {
		t.Errorf("schedule after the plan change %q", schedule)
	}
	updated, _ := store.FindByProjectID(inst.ProjectID)
	if updated.BackupSchedule != config.DefaultBackupSchedule {
		t.Errorf("recorded schedule %q", updated.BackupSchedule)
	}
}
