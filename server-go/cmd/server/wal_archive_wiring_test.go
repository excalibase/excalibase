package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

func failingArchiveCluster(since time.Time) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "postgresql.cnpg.io/v1", "kind": "Cluster",
		"metadata": map[string]interface{}{"name": "p1-postgres", "namespace": "ns-p1"},
		"status": map[string]interface{}{"conditions": []interface{}{
			map[string]interface{}{"type": "ContinuousArchiving", "status": "False", "lastTransitionTime": since.UTC().Format(time.RFC3339)},
		}},
	}}
}

func archiveWiringRun(t *testing.T, cfg config.AppConfig) []string {
	t.Helper()
	kube := k8s.NewMockClient()
	kube.CRDs["ns-p1/p1-postgres"] = failingArchiveCluster(time.Now().Add(-2 * time.Hour))
	instances := fakestore.NewInstances()
	_ = instances.Create(&domain.DatabaseInstance{ProjectID: "p1", OrgID: "org", Namespace: "ns-p1", DBType: domain.PostgreSQL, DeploymentMode: domain.ModeK8s, Status: "ACTIVE"})
	alerts := service.NewAlertingService(t.TempDir())
	if sampler := walArchiveSampler(cfg, kube, instances, alerts, nil); sampler != nil {
		sampler.Sample(context.Background())
	}
	var metrics []string
	for _, alert := range alerts.GetActiveAlerts() {
		metrics = append(metrics, alert.Metric)
	}
	return metrics
}

// EXC-784: on by default, so a database that cannot archive is reported with nothing set.
func TestWALArchiveSampler_RaisesWhenTheGuardIsOn(t *testing.T) {
	cfg := config.AppConfig{WALArchiveAlertAfter: 30 * time.Minute}
	if got := archiveWiringRun(t, cfg); len(got) != 1 || got[0] != "wal.archiving:ns-p1/p1-postgres" {
		t.Fatalf("alerts = %v", got)
	}
}

// Single-host databases have no CloudNativePG conditions to read.
func TestWALArchiveSampler_NoneOnSingleHost(t *testing.T) {
	cfg := config.AppConfig{ProvisionerMode: "docker", WALArchiveAlertAfter: time.Minute}
	if got := archiveWiringRun(t, cfg); len(got) != 0 {
		t.Fatalf("alerts = %v", got)
	}
}

func TestSamplerGroup_RunsEverySampler(t *testing.T) {
	var ran int
	group := service.SamplerGroup{countingSampler{&ran}, countingSampler{&ran}}
	group.Sample(context.Background())
	if ran != 2 {
		t.Fatalf("ran %d, want 2", ran)
	}
}

type countingSampler struct{ n *int }

func (c countingSampler) Sample(context.Context) { *c.n++ }

// The renewer alerts whenever there is an alert service.
func TestRenewalAlertsNeedAnAlertService(t *testing.T) {
	alerts := service.NewAlertingService(t.TempDir())
	renewer := service.NewBackupCredentialRenewer(service.BackupCredentialRenewerConfig{})
	on := config.AppConfig{WALArchiveAlertAfter: time.Minute}
	if !wireRenewalAlerts(on, renewer, alerts, nil) {
		t.Error("guard on: renewer alerts not wired")
	}
	if wireRenewalAlerts(on, renewer, nil, nil) {
		t.Error("no alert service: renewer alerts wired")
	}
}

func TestRoleCertAlertsNeedAnAlertService(t *testing.T) {
	alerts := service.NewAlertingService(t.TempDir())
	renewer := service.NewRoleCertificateRenewer(service.RoleCertificateRenewerConfig{})
	on := config.AppConfig{WALArchiveAlertAfter: time.Minute}
	if !wireRoleCertAlerts(on, renewer, alerts, nil) {
		t.Error("guard on: role certificate alerts not wired")
	}
	if wireRoleCertAlerts(on, renewer, nil, nil) {
		t.Error("no alert service: role certificate alerts wired")
	}
}

func TestAdminAlertNotifier_NilWithoutAMailerOrUserTable(t *testing.T) {
	if adminAlertNotifier(config.AppConfig{}, nil, nil, nil) != nil {
		t.Error("a notifier was built with nothing to mail through")
	}
}

// The single-host sweep alerts under the same threshold as the cluster check.
func TestHostWALAlertsNeedAnAlertService(t *testing.T) {
	alerts := service.NewAlertingService(t.TempDir())
	on := config.AppConfig{WALArchiveAlertAfter: 45 * time.Minute}
	got := hostWALAlertsOf(on, nil, alerts, nil)
	if !got.on || got.after != 45*time.Minute || got.alerts != alerts {
		t.Errorf("guard on: %+v", got)
	}
	if hostWALAlertsOf(on, nil, nil, nil).on {
		t.Error("no alert service: alerts wired")
	}
}

type stubMailer struct{}

func (stubMailer) Send(context.Context, email.Message) (string, error) { return "id", nil }

func TestAdminAlertNotifier_BuiltWithoutAnAlertTableToo(t *testing.T) {
	if adminAlertNotifier(config.AppConfig{}, &tablePlatformStore{}, stubMailer{}, nil) == nil {
		t.Error("no notifier when only the alert table is missing")
	}
}

func TestAdminAlertNotifier_BuiltWhenAMailerAndUserTableExist(t *testing.T) {
	if adminAlertNotifier(config.AppConfig{}, &tablePlatformStore{}, stubMailer{}, service.NewAlertingService(t.TempDir())) == nil {
		t.Error("no notifier with a mailer and a user table")
	}
	if adminAlertNotifier(config.AppConfig{}, &tablePlatformStore{}, nil, nil) != nil {
		t.Error("a notifier was built without a mailer")
	}
}

func TestNewHostWALSweep_BuildsWithAndWithoutAlerts(t *testing.T) {
	alerts := service.NewAlertingService(t.TempDir())
	for _, wired := range []hostWALAlerts{{}, {on: true, alerts: alerts, after: time.Minute}} {
		if newHostWALSweep(nil, nil, wired, nil) == nil {
			t.Errorf("no sweep for %+v", wired)
		}
	}
}

// With no scheduler there is nothing to hand out, and nothing may be touched.
func TestWireBackupScheduler_NilSchedulerTouchesNothing(t *testing.T) {
	wireBackupScheduler(nil, nil, nil)
}

// EXC-994: a database asleep in the warm pool whose owner paused the project
// is quiet, as an always-on paused cluster is; the sampler reads who paused.
func TestWALArchiveSampler_QuietForAPausedPooledDatabase(t *testing.T) {
	cluster := failingArchiveCluster(time.Now().Add(-2 * time.Hour))
	cluster.SetLabels(map[string]string{k8s.ServerlessLabel: "true"})
	cluster.SetAnnotations(map[string]string{"cnpg.io/hibernation": "on", k8s.FencedInstancesAnnotation: `["*"]`})
	kube := k8s.NewMockClient()
	kube.CRDs["ns-p1/p1-postgres"] = cluster
	instances := fakestore.NewInstances()
	_ = instances.Create(&domain.DatabaseInstance{ProjectID: "p1", OrgID: "org", Namespace: "ns-p1", DBType: domain.PostgreSQL, DeploymentMode: domain.ModeK8s, Status: string(domain.StatusPaused)})
	alerts := service.NewAlertingService(t.TempDir())
	sampler := walArchiveSampler(config.AppConfig{WALArchiveAlertAfter: 30 * time.Minute}, kube, instances, alerts, nil)
	sampler.Sample(context.Background())
	if got := alerts.GetActiveAlerts(); len(got) != 0 {
		t.Fatalf("a paused project raised %+v", got)
	}
}

func backlogWiringRun(t *testing.T, cfg config.AppConfig) []string {
	t.Helper()
	kube := k8s.NewMockClient()
	cluster := failingArchiveCluster(time.Now())
	cluster.Object["spec"] = map[string]interface{}{"storage": map[string]interface{}{"size": "5Gi"}}
	cluster.Object["status"] = map[string]interface{}{"currentPrimary": "p1-postgres-1",
		"conditions": []interface{}{map[string]interface{}{"type": "ContinuousArchiving", "status": "True"}}}
	kube.CRDs["ns-p1/p1-postgres"] = cluster
	kube.ExecOutput["ns-p1/p1-postgres-1"] = "HTTP/1.0 200 OK\r\n\r\ncnpg_collector_pg_wal_archive_status{value=\"ready\"} 265\n"
	instances := fakestore.NewInstances()
	_ = instances.Create(&domain.DatabaseInstance{ProjectID: "p1", OrgID: "org", Namespace: "ns-p1", DBType: domain.PostgreSQL, DeploymentMode: domain.ModeK8s, Status: "ACTIVE"})
	alerts := service.NewAlertingService(t.TempDir())
	if sampler := walBacklogSampler(cfg, kube, instances, alerts, nil); sampler != nil {
		sampler.Sample(context.Background())
	}
	var metrics []string
	for _, alert := range alerts.GetActiveAlerts() {
		metrics = append(metrics, alert.Metric)
	}
	return metrics
}

// EXC-1046: on with nothing set, and it does not wait for ContinuousArchiving to say False.
func TestWALBacklogSampler_RaisesWhileArchivingStillSaysTrue(t *testing.T) {
	if got := backlogWiringRun(t, config.AppConfig{}); len(got) != 1 || got[0] != "wal.backlog:ns-p1/p1-postgres" {
		t.Fatalf("alerts = %v", got)
	}
}

func TestWALBacklogSampler_NoneOnSingleHost(t *testing.T) {
	if got := backlogWiringRun(t, config.AppConfig{ProvisionerMode: "docker"}); len(got) != 0 {
		t.Fatalf("alerts = %v", got)
	}
}

func expiryWiringRun(t *testing.T, cfg config.AppConfig) []string {
	t.Helper()
	kube := k8s.NewMockClient()
	instances := fakestore.NewInstances()
	enabled := true
	_ = instances.Create(&domain.DatabaseInstance{ProjectID: "p1", OrgID: "org", Namespace: "ns-p1", DBType: domain.PostgreSQL, DeploymentMode: domain.ModeK8s, Status: "ACTIVE", BackupEnabled: &enabled})
	kube.Secrets["ns-p1/"+k8s.BackupCredentialsSecretName] = map[string][]byte{
		k8s.BackupCredentialsExpiresAtKey: []byte(time.Now().Add(30 * time.Minute).UTC().Format(time.RFC3339)),
	}
	alerts := service.NewAlertingService(t.TempDir())
	if sampler := backupExpirySampler(cfg, kube, instances, alerts, nil); sampler != nil {
		sampler.(interface{ SetStartupGrace(time.Duration) }).SetStartupGrace(0)
		sampler.Sample(context.Background())
	}
	var metrics []string
	for _, alert := range alerts.GetActiveAlerts() {
		metrics = append(metrics, alert.Metric)
	}
	return metrics
}

// EXC-1061: a login the renewer left unrenewed is raised by a check that does not depend on the renewer.
func TestBackupExpirySampler_RaisesForALoginTheRenewerLeftAlone(t *testing.T) {
	cfg := config.AppConfig{BackupCredentialsProvider: "r2", BackupCredentialsTTL: 12 * time.Hour}
	if got := expiryWiringRun(t, cfg); len(got) != 1 || got[0] != "backup.expiry:p1" {
		t.Fatalf("alerts = %v", got)
	}
}

func TestBackupExpirySampler_NoneWithoutTemporaryCredentialsOrOnSingleHost(t *testing.T) {
	for name, cfg := range map[string]config.AppConfig{
		"no provider": {BackupCredentialsTTL: 12 * time.Hour},
		"single host": {BackupCredentialsProvider: "r2", BackupCredentialsTTL: 12 * time.Hour, ProvisionerMode: "docker"},
	} {
		if got := expiryWiringRun(t, cfg); len(got) != 0 {
			t.Errorf("%s: alerts = %v", name, got)
		}
	}
}

// EXC-1061: with BACKUP_KEY_DIR set the platform follows a key rotated in its Secret without a restart.
func TestBackupDefaultsFollowTheKeyDirectory(t *testing.T) {
	dir := t.TempDir()
	write := func(id, secret string) {
		_ = os.WriteFile(filepath.Join(dir, "access-key-id"), []byte(id), 0o600)
		_ = os.WriteFile(filepath.Join(dir, "secret-access-key"), []byte(secret), 0o600)
	}
	write("id-1", "secret-1")
	t.Setenv("BACKUP_KEY_DIR", dir)
	cfg := config.AppConfig{BackupAccessKeyID: "env-id", BackupSecretAccessKey: "env-secret", BackupEndpoint: "https://a.r2.cloudflarestorage.com", BackupBucket: "b"}
	svc := service.NewProvisioningService(nil, nil, nil)
	if err := svc.SetBackupDefaults(backupDefaults(cfg)); err != nil {
		t.Fatal(err)
	}
	if got, _ := svc.BackupStorage(); got.AccessKeyID != "id-1" {
		t.Fatalf("key %q, want the directory's", got.AccessKeyID)
	}
	write("id-2", "secret-2")
	if got, _ := svc.BackupStorage(); got.AccessKeyID != "id-2" || got.SecretAccessKey != "secret-2" {
		t.Fatalf("after the rotation: %q", got.AccessKeyID)
	}
}

// EXC-1060: the upload checks tell the failing project's own owners, not only the platform's admins.
func TestUploadSamplersTellTheProjectsOwners(t *testing.T) {
	kube := k8s.NewMockClient()
	kube.CRDs["ns-p1/p1-postgres"] = failingArchiveCluster(time.Now().Add(-2 * time.Hour))
	instances := fakestore.NewInstances()
	_ = instances.Create(&domain.DatabaseInstance{ProjectID: "p1", OrgID: "org", Namespace: "ns-p1", DBType: domain.PostgreSQL, DeploymentMode: domain.ModeK8s, Status: "ACTIVE"})
	alerts := service.NewAlertingService(t.TempDir())
	notices := service.NewCustomerDiskNotices(alerts, instances, nil, nil, nil, service.DiskNoticeConfig{})

	sampler := walArchiveSampler(config.AppConfig{}, kube, instances, alerts, nil)
	tellCustomers(sampler, notices, instances)
	sampler.Sample(context.Background())

	open := alerts.GetActiveAlertsForProject("p1")
	if len(open) != 1 || open[0].Metric != "uploads.failing" {
		t.Fatalf("project alerts = %+v, want the uploads warning", open)
	}
	tellCustomers(nil, notices, instances) // a platform with no clusters has no sampler: nothing to attach
}
