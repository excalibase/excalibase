package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// EXC-1045: a hosted customer keeps one full backup a day for 7 days, on every plan.

func hostedBackup(retention int, schedule string) *domain.BackupSettings {
	return &domain.BackupSettings{Enabled: true, Schedule: schedule, Retention: retention}
}

// storedRetentionPolicy is the retentionPolicy the project's ObjectStore carries ("" when it has none: the
// archive is then kept forever).
func storedRetentionPolicy(mock *k8s.MockClient) (string, bool) {
	for _, crd := range mock.CRDs {
		if crd.GetKind() == "ObjectStore" {
			policy, found, _ := unstructured.NestedString(crd.Object, "spec", "retentionPolicy")
			return policy, found
		}
	}
	return "", false
}

func TestHostedCreateRefusesMoreThanSevenDays(t *testing.T) {
	for _, days := range []int{8, 30, 365} {
		svc, _, mock := setupProvisioningTest(t)
		err := provisionOnTier(t, svc, domain.Standard, hostedBackup(days, "0 2 * * *"))
		if !errors.Is(err, config.ErrBackupRetentionLimit) {
			t.Fatalf("%d days: err = %v, want ErrBackupRetentionLimit", days, err)
		}
		if rows := projectRows(t, svc); rows != 0 || len(mock.CRDs) != 0 || len(mock.Namespaces) != 0 {
			t.Errorf("%d days: a refused create left rows=%d crds=%d namespaces=%d", days, rows, len(mock.CRDs), len(mock.Namespaces))
		}
	}
	// The control: the same request at 7 days is admitted, so the refusal above is the limit and nothing else.
	svc, _, mock := setupProvisioningTest(t)
	if err := provisionOnTier(t, svc, domain.Standard, hostedBackup(7, "0 2 * * *")); err != nil {
		t.Fatalf("7 days: %v", err)
	}
	if policy, _ := storedRetentionPolicy(mock); policy != "7d" {
		t.Errorf("retentionPolicy = %q, want 7d", policy)
	}
}

func TestHostedCreateRefusesABackupMoreOftenThanDaily(t *testing.T) {
	for _, schedule := range []string{"0 * * * *", "@hourly", "0 */6 * * *", "0 2,14 * * *"} {
		svc, _, mock := setupProvisioningTest(t)
		err := provisionOnTier(t, svc, domain.Free, hostedBackup(7, schedule))
		if !errors.Is(err, config.ErrBackupFrequencyLimit) {
			t.Fatalf("%q: err = %v, want ErrBackupFrequencyLimit", schedule, err)
		}
		if rows := projectRows(t, svc); rows != 0 || len(mock.CRDs) != 0 {
			t.Errorf("%q: a refused create left rows=%d crds=%d", schedule, rows, len(mock.CRDs))
		}
	}
	for _, schedule := range []string{"0 2 * * *", "@daily", "0 3 * * 1"} {
		svc, _, _ := setupProvisioningTest(t)
		if err := provisionOnTier(t, svc, domain.Free, hostedBackup(7, schedule)); err != nil {
			t.Errorf("%q must be admitted: %v", schedule, err)
		}
	}
}

// Today a retention of 0 (or left out) on an enabled backup builds an ObjectStore with no retentionPolicy: the
// archive is kept forever.
func TestHostedCreateSettlesAMissingRetentionToSevenDays(t *testing.T) {
	for name, backup := range map[string]*domain.BackupSettings{
		"zero":    hostedBackup(0, "0 2 * * *"),
		"omitted": {Enabled: true, Schedule: "0 2 * * *"},
		"nothing": nil,
	} {
		t.Run(name, func(t *testing.T) {
			svc, store, mock := setupProvisioningTest(t)
			if err := provisionOnTier(t, svc, domain.Standard, backup); err != nil {
				t.Fatalf("Provision: %v", err)
			}
			if policy, found := storedRetentionPolicy(mock); !found || policy != "7d" {
				t.Errorf("retentionPolicy = %q (found %v), want 7d: a backup with no retention is kept forever", policy, found)
			}
			all, _ := store.FindAll()
			if len(all) != 1 || all[0].BackupRetentionDays == nil || *all[0].BackupRetentionDays != 7 {
				t.Errorf("the row records %+v, want 7 days", all)
			}
		})
	}
}

func TestSelfHostedKeepsTodaysLimits(t *testing.T) {
	svc, _, mock := setupProvisioningTest(t)
	svc.SetSelfHostedMode(true)
	if err := provisionOnTier(t, svc, domain.Standard, hostedBackup(90, "0 * * * *")); err != nil {
		t.Fatalf("self-hosted 90 days hourly: %v", err)
	}
	if policy, _ := storedRetentionPolicy(mock); policy != "90d" {
		t.Errorf("retentionPolicy = %q, want 90d", policy)
	}
	svc2, _, _ := setupProvisioningTest(t)
	svc2.SetSelfHostedMode(true)
	if err := provisionOnTier(t, svc2, domain.Standard, hostedBackup(366, "0 2 * * *")); err == nil {
		t.Error("self-hosted still refuses more than 365 days")
	}
	svc3, _, mock3 := setupProvisioningTest(t)
	svc3.SetSelfHostedMode(true)
	if err := provisionOnTier(t, svc3, domain.Standard, hostedBackup(0, "0 2 * * *")); err != nil {
		t.Fatalf("self-hosted retention 0: %v", err)
	}
	if _, found := storedRetentionPolicy(mock3); found {
		t.Error("self-hosted keeps today's meaning of 0 (no policy); only the hosted platform settles it")
	}
}

func TestHostedMySQLRetentionIsLimitedLikePostgres(t *testing.T) {
	svc, _, _ := setupMySQLTest(t)
	setOrgTier(svc, "org1", domain.Standard)
	req := mysqlProvisionRequest("")
	req.Backup = &domain.BackupSettings{Enabled: true, Retention: 30}
	if _, err := svc.Provision(context.Background(), req); !errors.Is(err, config.ErrBackupRetentionLimit) {
		t.Fatalf("MySQL 30 days: %v, want ErrBackupRetentionLimit", err)
	}
	req.Backup = &domain.BackupSettings{Enabled: true}
	resp, err := svc.Provision(context.Background(), req)
	if err != nil {
		t.Fatalf("MySQL with no retention: %v", err)
	}
	inst, _ := svc.store.FindByProjectID(resp.ProjectID)
	if inst.BackupRetentionDays == nil || *inst.BackupRetentionDays != 7 {
		t.Errorf("MySQL retention = %v, want 7 (the sweep refuses to prune a project with none, so it would grow forever)", inst.BackupRetentionDays)
	}
	if want, _ := config.MySQLBackupSchedule(domain.Standard); inst.BackupSchedule != want {
		t.Errorf("MySQL schedule = %q, want the plan's %q unchanged", inst.BackupSchedule, want)
	}
}

func TestHostedAddDatabaseRefusesWhatCreateRefuses(t *testing.T) {
	svc, _, _ := setupProvisioningTest(t)
	created := createWithoutDatabase(t, svc)
	req := addPostgres()
	req.Backup = hostedBackup(30, "0 2 * * *")
	_, err := svc.AddDatabase(context.Background(), created.ProjectID, req)
	if !errors.Is(err, config.ErrBackupRetentionLimit) || !errors.Is(err, ErrDatabaseRequestInvalid) {
		t.Fatalf("add with 30 days: %v, want the limit inside ErrDatabaseRequestInvalid (a 400)", err)
	}
	req.Backup = hostedBackup(7, "0 * * * *")
	if _, err := svc.AddDatabase(context.Background(), created.ProjectID, req); !errors.Is(err, config.ErrBackupFrequencyLimit) {
		t.Fatalf("add hourly: %v", err)
	}
	req.Backup = hostedBackup(7, "0 2 * * *")
	if _, err := svc.AddDatabase(context.Background(), created.ProjectID, req); err != nil {
		t.Fatalf("the control (7 days, daily) must be admitted: %v", err)
	}
}

func TestHostedContainerDatabaseRefusesWhatCreateRefuses(t *testing.T) {
	f := newContainerAddFixture(t)
	req := addPostgres()
	req.Backup = hostedBackup(30, "0 2 * * *")
	if _, err := f.add(req); !errors.Is(err, config.ErrBackupRetentionLimit) || !errors.Is(err, ErrDatabaseRequestInvalid) {
		t.Fatalf("container add with 30 days: %v", err)
	}
	req.Backup = hostedBackup(7, "*/30 * * * *")
	if _, err := f.add(req); !errors.Is(err, config.ErrBackupFrequencyLimit) {
		t.Fatalf("container add every 30 minutes: %v", err)
	}
	if n := f.databases(t); n != 0 {
		t.Errorf("a refused add left %d databases", n)
	}
	req.Backup = hostedBackup(7, "0 2 * * *")
	if _, err := f.add(req); err != nil {
		t.Fatalf("the control must be admitted: %v", err)
	}
}

func TestSelfHostedAddDatabaseKeepsTodaysLimits(t *testing.T) {
	svc, _, _ := setupProvisioningTest(t)
	svc.SetSelfHostedMode(true)
	created := createWithoutDatabase(t, svc)
	req := addPostgres()
	req.Backup = hostedBackup(30, "0 * * * *")
	if _, err := svc.AddDatabase(context.Background(), created.ProjectID, req); err != nil {
		t.Fatalf("self-hosted add: %v", err)
	}
}

// What a restore into a new project and a promoted replica are given comes from the platform's defaults, not from
// the request or the source: hosted, those are never past the limit.
func TestHostedRestoreAndPromotionPlansNeverExceedTheLimit(t *testing.T) {
	svc, _, kube := setupProvisioningTest(t)
	kube.CRDs["/src-postgres"] = &unstructured.Unstructured{Object: map[string]any{"metadata": map[string]any{"name": "src-postgres"}}}
	if err := svc.SetBackupDefaults(&BackupDefaults{AccessKeyID: "k", SecretAccessKey: "s", Endpoint: testR2Endpoint, Bucket: "b",
		Schedule: "0 * * * *", RetentionDays: 90}); err != nil {
		t.Fatal(err)
	}
	svc.SetBackupCredentials(newTestIssuer(t, &recordingMinter{}, newFakeObjectDeleter()))
	setOrgTier(svc, "org1", domain.Standard)
	// A source with other values than the limit: the restore must neither fail on them nor carry them over.
	days := 30
	source := &domain.DatabaseInstance{ProjectID: "src", OrgID: "org1", StorageSize: "50Gi", Infra: domain.NewInfraNames("src"),
		BackupSchedule: "0 * * * *", BackupRetentionDays: &days}
	plan, err := svc.RestorePlan(context.Background(), source)
	if err != nil {
		t.Fatalf("RestorePlan of a source with 30 days: %v", err)
	}
	if plan.Backup.Retention != 7 || plan.Backup.Schedule != defaultBackupSchedule {
		t.Errorf("restore plan backup = %+v, want 7 days once a day", plan.Backup)
	}
	promotion, err := svc.promotionBackupPlan(context.Background(), &domain.DatabaseInstance{Tier: domain.Standard})
	if err != nil {
		t.Fatalf("promotionBackupPlan: %v", err)
	}
	if promotion.retentionDays != 7 || promotion.schedule != defaultBackupSchedule {
		t.Errorf("promotion backup = %d days %q, want 7 days once a day", promotion.retentionDays, promotion.schedule)
	}
	// Self-hosted takes the platform's defaults as they are.
	svc.SetSelfHostedMode(true)
	if plan, err = svc.RestorePlan(context.Background(), source); err != nil || plan.Backup.Retention != 90 {
		t.Errorf("self-hosted restore plan = %+v, %v; want the configured 90 days", plan.Backup, err)
	}
}

// Existing projects are not changed and nothing of theirs is pruned: a plan change, a resume and the retention
// sweep leave a project that holds other values as it is.
func legacyBackupRow(inst *domain.DatabaseInstance) {
	enabled, days := true, 30
	inst.BackupEnabled, inst.BackupSchedule, inst.BackupRetentionDays = &enabled, "0 * * * *", &days
}

func TestAPlanChangeLeavesAnExistingProjectsBackupSettingsAlone(t *testing.T) {
	svc, store, _ := setupClusterChangeTest(t)
	inst, _ := store.FindByProjectID(testOpsDB)
	legacyBackupRow(inst)
	if err := store.Update(inst); err != nil {
		t.Fatal(err)
	}
	setOrgTier(svc, "org1", domain.Standard)
	if err := svc.ApplyOrgTier(context.Background(), testOpsDB, domain.Standard, AcceptRestart); err != nil {
		t.Fatalf("a plan change of a project with 30 days hourly must not fail: %v", err)
	}
	got, _ := store.FindByProjectID(testOpsDB)
	if got.Tier != domain.Standard || got.BackupSchedule != "0 * * * *" || got.BackupRetentionDays == nil || *got.BackupRetentionDays != 30 {
		t.Errorf("after the plan change: tier %s schedule %q retention %v", got.Tier, got.BackupSchedule, got.BackupRetentionDays)
	}
}

func TestResumeLeavesAnExistingProjectsBackupSettingsAlone(t *testing.T) {
	svc, store, _, _ := setupPauseTest(t)
	inst := &domain.DatabaseInstance{ProjectID: "p1", OrgID: "o", Status: string(domain.StatusPaused), DeploymentMode: domain.ModeDocker,
		Tier: domain.Free, Namespace: "container-p1", PauseReason: domain.PauseReasonIdle7Days}
	legacyBackupRow(inst)
	if err := store.Create(inst); err != nil {
		t.Fatal(err)
	}
	if err := svc.Resume(context.Background(), "p1"); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	got, _ := store.FindByProjectID("p1")
	if got.Status != "ACTIVE" || got.BackupSchedule != "0 * * * *" || got.BackupRetentionDays == nil || *got.BackupRetentionDays != 30 {
		t.Errorf("after resume: %s %q %v", got.Status, got.BackupSchedule, got.BackupRetentionDays)
	}
}

func TestTheRetentionSweepKeepsWhatAnExistingProjectsLongerRetentionKeeps(t *testing.T) {
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	days := 30
	lab.source.BackupRetentionDays = &days
	// Twenty days on: past the 7 days a new project gets, inside the 30 this one was created with.
	lab.now = at(7, 0).Add(20 * 24 * time.Hour)
	store := emptyInstanceStore(t)
	if err := store.Create(lab.source); err != nil {
		t.Fatal(err)
	}
	svc := NewBackupServiceWithAdapters(store, map[domain.DeploymentMode]BackupAdapter{domain.ModeK8s: &fakeAdapter{}}, "")
	svc.RegisterEngineAdapter(domain.ModeK8s, domain.MySQL, lab.adapter)
	report := svc.PurgeExpiredBackups(context.Background())
	if len(report.Failed) != 0 || report.Objects != 0 {
		t.Fatalf("report %+v: nothing may be deleted inside the project's own 30 days", report)
	}
}

var _ = storage.ErrProjectHasDatabase

// "365 days or fewer" would tell a hosted caller that 200 days is fine.
func TestHostedPastTheEveryInstallCeilingStillNamesThePlansLimit(t *testing.T) {
	svc, _, _ := setupProvisioningTest(t)
	if err := provisionOnTier(t, svc, domain.Standard, hostedBackup(9999, "0 2 * * *")); !errors.Is(err, config.ErrBackupRetentionLimit) {
		t.Fatalf("create with 9999 days: %v", err)
	}
	created := createWithoutDatabase(t, svc)
	req := addPostgres()
	req.Backup = hostedBackup(9999, "0 2 * * *")
	if _, err := svc.AddDatabase(context.Background(), created.ProjectID, req); !errors.Is(err, config.ErrBackupRetentionLimit) {
		t.Fatalf("add with 9999 days: %v", err)
	}
	selfHosted, _, _ := setupProvisioningTest(t)
	selfHosted.SetSelfHostedMode(true)
	if err := provisionOnTier(t, selfHosted, domain.Standard, hostedBackup(9999, "0 2 * * *")); err == nil || errors.Is(err, config.ErrBackupRetentionLimit) {
		t.Fatalf("self-hosted keeps its own 365-day message: %v", err)
	}
}
