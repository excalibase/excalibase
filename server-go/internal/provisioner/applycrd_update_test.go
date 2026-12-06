package provisioner

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const (
	firstNightly  = "0 3 * * *"
	secondNightly = "0 4 * * *"
	nestedSpec    = "spec"
)

func storedSpecField(t *testing.T, mock *k8s.MockClient, key, field string) string {
	t.Helper()
	obj, ok := mock.CRDs[key]
	if !ok {
		t.Fatalf("%s is not stored", key)
	}
	value, _, _ := unstructured.NestedString(obj.Object, nestedSpec, field)
	return value
}

// An existing ScheduledBackup is replaced under the version just read; a bare replace is refused by the API
// server, so re-running the schedule setting used to fail on a real cluster (EXC-758, EXC-508).
func TestPostgreSQLConfigureBackup_ReplacesAnExistingSchedule(t *testing.T) {
	mock, prov := setupHibernationTest(t)
	mock.StrictCRDUpdates = true
	ctx := context.Background()
	if err := prov.ConfigureBackup(ctx, pauseTestNS, pauseTestProject, firstNightly, 7); err != nil {
		t.Fatalf("first ConfigureBackup: %v", err)
	}
	first := storedSpecField(t, mock, pauseScheduleKey, "schedule")

	if err := prov.ConfigureBackup(ctx, pauseTestNS, pauseTestProject, secondNightly, 7); err != nil {
		t.Fatalf("second ConfigureBackup: %v", err)
	}
	if second := storedSpecField(t, mock, pauseScheduleKey, "schedule"); second == first {
		t.Fatalf("the schedule stayed %q", first)
	}
}

// cert-manager objects of a project that exists are updated, not re-created (EXC-589).
func TestMySQLApplyTLS_UpdatesTheCertificatesOfAnExistingProject(t *testing.T) {
	mock, prov := newMySQLTest(t)
	ctx := context.Background()
	opts := k8s.MySQLClusterOpts{ProjectID: mysqlTestProject, Namespace: mysqlTestNS}
	if err := prov.applyTLS(ctx, opts); err != nil {
		t.Fatalf("first applyTLS: %v", err)
	}
	mock.StrictCRDUpdates = true
	prov.SetPublicDomainSuffix("db.example.com")

	if err := prov.applyTLS(ctx, opts); err != nil {
		t.Fatalf("second applyTLS: %v", err)
	}
	names, _, _ := unstructured.NestedStringSlice(mock.CRDs[mysqlTestNS+"/proj-my1-mysql-server"].Object, nestedSpec, "dnsNames")
	if len(names) == 0 || names[len(names)-1] == "" {
		t.Fatalf("the certificate names %v", names)
	}
	found := false
	for _, name := range names {
		found = found || name == "proj-my1.db.example.com"
	}
	if !found {
		t.Errorf("the update did not reach the stored certificate: %v", names)
	}
}

// The BackupPolicy of a project that already has one is replaced under its version (EXC-586).
func TestMySQLAttachBackups_ReplacesAnExistingPolicy(t *testing.T) {
	mock, prov := newMySQLTest(t)
	ctx := context.Background()
	if _, err := prov.ProvisionWithRollback(ctx, mysqlBackupRequest(), mysqlFree, recordingContext()); err != nil {
		t.Fatalf("ProvisionWithRollback: %v", err)
	}
	mock.StrictCRDUpdates = true
	policyKey := mysqlTestNS + "/" + mysqlTestProject + "-mysql-backup"
	before := storedSpecField(t, mock, policyKey, "schedule")
	opts := k8s.MySQLBackupOpts{ProjectID: mysqlTestProject, Namespace: mysqlTestNS, Schedule: "0 1 * * *",
		Plan: mysqlFree, Disk: "1Gi", Store: prov.BackupStore(projectBackupCreds())}

	if err := prov.AttachBackups(ctx, opts); err != nil {
		t.Fatalf("AttachBackups on an existing policy: %v", err)
	}
	if after := storedSpecField(t, mock, policyKey, "schedule"); after == before {
		t.Fatalf("the policy schedule stayed %q", before)
	}
}
