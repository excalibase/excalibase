package service

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

const (
	testOpsDB         = "ops-db"
	testOpsDBNS       = "org1-ops-db"
	testExpectedErr   = "expected error"
	testOpsDBPostgres = "ops-db-postgres"
)

func setupOpsTest(t *testing.T) (*ProvisioningService, *storage.FileSystemStore, *k8s.MockClient) {
	t.Helper()
	dir := t.TempDir()
	store, _ := storage.NewFileSystemStore(dir)
	mock := k8s.NewMockClient()
	pgProv := provisioner.NewPostgreSQLProvisioner(mock, "")
	factory := provisioner.NewFactory(pgProv)
	svc := NewProvisioningService(store, factory, mock)

	port := 5432
	store.Create(&domain.DatabaseInstance{
		ProjectID: testOpsDB, OrgID: "org1", Namespace: testOpsDBNS,
		DBType: domain.PostgreSQL, Tier: domain.Free, Status: "ACTIVE", PostgresVersion: "17",
		Host: "h.local", Port: &port, DatabaseName: "app",
		Username: "app", Password: testutil.FixturePassword(testOpsDB), SSLMode: "require",
	})
	mock.ExecOutput["org1-ops-db/ops-db-postgres-1"] = "log line 1\nlog line 2"

	return svc, store, mock
}

func TestSetMaintenanceWindow(t *testing.T) {
	svc, store, _ := setupOpsTest(t)

	err := svc.SetMaintenanceWindow(context.Background(), testOpsDB, domain.MaintenanceWindowConfig{
		Window:          "sunday 03:00",
		DurationMinutes: 60,
		AutoUpgrade:     boolRef(true),
	})
	if err != nil {
		t.Fatalf("SetMaintenanceWindow: %v", err)
	}

	inst, _ := store.FindByProjectID(testOpsDB)
	if inst.MaintenanceWindow != "sunday 03:00" {
		t.Errorf("window: got %s", inst.MaintenanceWindow)
	}
	if inst.MaintenanceWindowDurationMinutes == nil || *inst.MaintenanceWindowDurationMinutes != 60 {
		t.Error("duration not set")
	}
	if inst.AutoMinorVersionUpgrade == nil || !*inst.AutoMinorVersionUpgrade {
		t.Error("auto upgrade not set")
	}
}

func TestGetMaintenanceWindow(t *testing.T) {
	svc, _, _ := setupOpsTest(t)

	svc.SetMaintenanceWindow(context.Background(), testOpsDB, domain.MaintenanceWindowConfig{
		Window: "monday 04:00", DurationMinutes: 60, AutoUpgrade: boolRef(false),
	})

	cfg, err := svc.GetMaintenanceWindow(testOpsDB)
	if err != nil {
		t.Fatalf("GetMaintenanceWindow: %v", err)
	}
	if cfg.Window != "monday 04:00" {
		t.Errorf("window: got %s", cfg.Window)
	}
	if cfg.DurationMinutes != 60 {
		t.Errorf("duration: got %d", cfg.DurationMinutes)
	}
}

func boolRef(b bool) *bool { return &b }

// EXC-902: Studio shows the window the updates really use and when it next opens.
func TestGetMaintenanceWindowAnswersTheDefaultWindowAndTheNextRun(t *testing.T) {
	svc, _, _ := setupOpsTest(t)
	before := time.Now().UTC()
	cfg, err := svc.GetMaintenanceWindow(testOpsDB)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Window != domain.DefaultMaintenanceWindow || cfg.DurationMinutes != domain.DefaultMaintenanceDurationMinutes {
		t.Errorf("window %q for %d minutes, want the default", cfg.Window, cfg.DurationMinutes)
	}
	next := cfg.NextRunAt
	// inside the window the next run is the one in progress, so it may start up to one window before now
	windowStart := before.Add(-time.Duration(cfg.DurationMinutes) * time.Minute)
	if next == nil || next.Before(windowStart) || next.After(before.AddDate(0, 0, 7)) ||
		next.Weekday() != time.Sunday || next.Hour() != 2 || next.Minute() != 0 || next.Location() != time.UTC {
		t.Errorf("next run %v", next)
	}
}

func TestGetMaintenanceWindowNamesNoNextRunWhileUpdatesAreOff(t *testing.T) {
	svc, _, _ := setupOpsTest(t)
	_ = svc.SetMaintenanceWindow(context.Background(), testOpsDB, domain.MaintenanceWindowConfig{Window: "monday 04:00", DurationMinutes: 60, AutoUpgrade: boolRef(false)})
	cfg, _ := svc.GetMaintenanceWindow(testOpsDB)
	if cfg.NextRunAt != nil {
		t.Errorf("an opted-out database has a next run: %v", cfg.NextRunAt)
	}
	if cfg.Window != "monday 04:00" || cfg.DurationMinutes != 60 {
		t.Errorf("its own window was not kept: %+v", cfg)
	}
}

func TestMaintenanceWindowWithoutASettingLeavesTheDatabaseTakingPart(t *testing.T) {
	svc, _, _ := setupOpsTest(t)
	err := svc.SetMaintenanceWindow(context.Background(), testOpsDB, domain.MaintenanceWindowConfig{Window: "monday 04:00", DurationMinutes: 60})
	if err != nil {
		t.Fatalf("SetMaintenanceWindow: %v", err)
	}
	cfg, err := svc.GetMaintenanceWindow(testOpsDB)
	if err != nil {
		t.Fatalf("GetMaintenanceWindow: %v", err)
	}
	if cfg.AutoUpgrade == nil || !*cfg.AutoUpgrade {
		t.Errorf("a window set without the field opted the database out: %v", cfg.AutoUpgrade)
	}
}

func TestMaintenanceWindowOptOutIsKept(t *testing.T) {
	svc, _, _ := setupOpsTest(t)
	_ = svc.SetMaintenanceWindow(context.Background(), testOpsDB, domain.MaintenanceWindowConfig{Window: "monday 04:00", DurationMinutes: 60, AutoUpgrade: boolRef(false)})
	_ = svc.SetMaintenanceWindow(context.Background(), testOpsDB, domain.MaintenanceWindowConfig{Window: "tuesday 04:00", DurationMinutes: 60})
	cfg, _ := svc.GetMaintenanceWindow(testOpsDB)
	if cfg.AutoUpgrade == nil || *cfg.AutoUpgrade {
		t.Errorf("a later window change without the field undid the opt-out: %v", cfg.AutoUpgrade)
	}
}

type fakeSkipReader struct {
	skip *domain.MaintenanceSkip
	err  error
}

func (f fakeSkipReader) MaintenanceSkip(context.Context, string) (*domain.MaintenanceSkip, error) {
	return f.skip, f.err
}

func TestGetMaintenanceWindowShowsWhyUpdatesSkippedTheDatabase(t *testing.T) {
	svc, _, _ := setupOpsTest(t)
	cfg, _ := svc.GetMaintenanceWindow(testOpsDB)
	if cfg.LastSkip != nil {
		t.Fatalf("a skip with nothing wired: %+v", cfg.LastSkip)
	}
	want := &domain.MaintenanceSkip{Reason: "no completed backup yet", At: time.Date(2026, 11, 29, 2, 0, 0, 0, time.UTC)}
	svc.SetMaintenanceSkips(fakeSkipReader{skip: want})
	cfg, err := svc.GetMaintenanceWindow(testOpsDB)
	if err != nil {
		t.Fatalf("GetMaintenanceWindow: %v", err)
	}
	if cfg.LastSkip == nil || cfg.LastSkip.Reason != want.Reason || !cfg.LastSkip.At.Equal(want.At) {
		t.Errorf("lastSkip = %+v, want %+v", cfg.LastSkip, want)
	}
}

func TestMaintenanceWindowRecordsOnlyAChoiceTheOwnerNamed(t *testing.T) {
	svc, _, _ := setupOpsTest(t)
	store := &fakeMaintenanceStore{}
	svc.SetMaintenanceChoices(store)
	ctx := context.Background()
	if err := svc.SetMaintenanceWindow(ctx, testOpsDB, domain.MaintenanceWindowConfig{Window: "monday 04:00", DurationMinutes: 60}); err != nil {
		t.Fatalf("window only: %v", err)
	}
	if len(store.choices) != 0 {
		t.Fatalf("a window change with no choice recorded one: %v", store.choices)
	}
	if err := svc.SetMaintenanceWindow(ctx, testOpsDB, domain.MaintenanceWindowConfig{Window: "monday 04:00", DurationMinutes: 60, AutoUpgrade: boolRef(false)}); err != nil {
		t.Fatalf("opt out: %v", err)
	}
	if len(store.choices) != 1 || store.choices[0] != testOpsDB {
		t.Fatalf("the owner's opt-out was not recorded as a choice: %v", store.choices)
	}
}

func TestGetMaintenanceWindowStillAnswersWhenTheSkipCannotBeRead(t *testing.T) {
	svc, _, _ := setupOpsTest(t)
	_ = svc.SetMaintenanceWindow(context.Background(), testOpsDB, domain.MaintenanceWindowConfig{Window: "monday 04:00", DurationMinutes: 60})
	svc.SetMaintenanceSkips(fakeSkipReader{err: errors.New("pq: connection to 10.1.2.3 refused")})
	cfg, err := svc.GetMaintenanceWindow(testOpsDB)
	if err != nil {
		t.Fatalf("a skip that cannot be read failed the whole answer: %v", err)
	}
	if cfg.LastSkip != nil || cfg.Window != "monday 04:00" {
		t.Errorf("cfg = %+v, want the window and no skip", cfg)
	}
}

func TestGetMaintenanceWindowNotFound(t *testing.T) {
	svc, _, _ := setupOpsTest(t)
	_, err := svc.GetMaintenanceWindow("nonexistent")
	if err == nil {
		t.Error(testExpectedErr)
	}
}

func TestGetLogsNotFound(t *testing.T) {
	svc, _, _ := setupOpsTest(t)
	_, err := svc.GetLogs(context.Background(), "nope", 50)
	if err == nil {
		t.Error(testExpectedErr)
	}
}

// The rotation sequence itself is covered in credential_rotation_test.go,
// which drives it with the vault, verifier and change publisher it needs.

func TestRotateCredentialsNotFound(t *testing.T) {
	svc, _, _ := setupOpsTest(t)
	_, err := svc.RotateCredentials(context.Background(), "nope")
	if err == nil {
		t.Error(testExpectedErr)
	}
}

func TestGeneratePassword(t *testing.T) {
	p1 := generatePassword(32)
	p2 := generatePassword(32)

	if len(p1) != 32 {
		t.Errorf("length: got %d, want 32", len(p1))
	}
	if p1 == p2 {
		t.Error("passwords should be unique")
	}
}

func TestUpgradeVersion(t *testing.T) {
	svc, _, mock := setupOpsTest(t)

	clusterObj := k8s.BuildPostgreSQLCluster(k8s.PostgreSQLClusterOpts{
		ProjectID: testOpsDB, Infra: domain.NewInfraNames(testOpsDB), Namespace: testOpsDBNS,
		Tier: config.TierConfig{Instances: 1, StorageSize: "5Gi", Memory: "512Mi", CPU: "0.5"},
	})
	mock.ApplyCRD(context.Background(), k8s.CNPGClusterGVR, testOpsDBNS, clusterObj)

	err := svc.UpgradeVersion(context.Background(), testOpsDB, "17")
	if err != nil {
		t.Fatalf("UpgradeVersion: %v", err)
	}

	// The upgrade resolves the catalogue's digest-pinned image for the major,
	// never a tag built from the version string.
	want, err := config.PostgresImage("17")
	if err != nil {
		t.Fatalf("resolve image: %v", err)
	}
	got, _ := mock.GetCRD(context.Background(), k8s.CNPGClusterGVR, testOpsDBNS, testOpsDBPostgres)
	spec := got.Object["spec"].(map[string]interface{})
	if spec["imageName"] != want {
		t.Errorf("imageName: got %v, want %v", spec["imageName"], want)
	}
}

// CNPG refuses a switchover update that changes the image and Postgres
// parameters together, so a minor upgrade changes the image and nothing else.
func TestUpgradeVersionChangesOnlyTheImage(t *testing.T) {
	svc, _, mock := setupOpsTest(t)
	clusterObj := k8s.BuildPostgreSQLCluster(k8s.PostgreSQLClusterOpts{
		ProjectID: testOpsDB, Infra: domain.NewInfraNames(testOpsDB), Namespace: testOpsDBNS, ImageName: "excalibase/postgresql:17@sha256:old",
		Tier:       config.TierConfig{Instances: 3, StorageSize: "50Gi", Memory: "4Gi", CPU: "2", StatementTimeout: "30s"},
		Parameters: map[string]string{"work_mem": "16MB"},
	})
	before := clusterObj.DeepCopy()
	mock.ApplyCRD(context.Background(), k8s.CNPGClusterGVR, testOpsDBNS, clusterObj)
	applied := len(mock.Calls)

	if err := svc.UpgradeVersion(context.Background(), testOpsDB, "17"); err != nil {
		t.Fatalf("UpgradeVersion: %v", err)
	}
	// The fetched object carries its resourceVersion; only an update accepts it
	// (a create-first apply is refused by the API server).
	upgradeCalls := strings.Join(mock.Calls[applied:], " ")
	if !strings.Contains(upgradeCalls, "UpdateCRD:") || strings.Contains(upgradeCalls, "ApplyCRD") {
		t.Errorf("the upgrade must update the fetched cluster in place, calls: %s", upgradeCalls)
	}
	got, _ := mock.GetCRD(context.Background(), k8s.CNPGClusterGVR, testOpsDBNS, testOpsDBPostgres)
	gotSpec := got.DeepCopy().Object["spec"].(map[string]interface{})
	wantSpec := before.Object["spec"].(map[string]interface{})
	if gotSpec["imageName"] == wantSpec["imageName"] {
		t.Fatal("the image must move to the catalogue's")
	}
	delete(gotSpec, "imageName")
	delete(wantSpec, "imageName")
	if !reflect.DeepEqual(gotSpec, wantSpec) {
		t.Errorf("a minor upgrade changed more than the image:\n got %v\nwant %v", gotSpec, wantSpec)
	}
}

func TestUpgradeVersionNotFound(t *testing.T) {
	svc, _, _ := setupOpsTest(t)
	err := svc.UpgradeVersion(context.Background(), "nope", "17")
	if err == nil {
		t.Error(testExpectedErr)
	}
}

// A database the updater never touches has no next run to promise.
func TestGetMaintenanceWindowNamesNoNextRunWhereUpdatesDoNotRun(t *testing.T) {
	cases := map[string]func(*domain.DatabaseInstance){
		"documentdb":  func(i *domain.DatabaseInstance) { i.DocumentDB = true },
		"paused":      func(i *domain.DatabaseInstance) { i.Status = "PAUSED" },
		"single host": func(i *domain.DatabaseInstance) { i.DeploymentMode = domain.ModeDocker },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			svc, store, _ := setupOpsTest(t)
			inst, _ := store.FindByProjectID(testOpsDB)
			change(inst)
			if err := store.Update(inst); err != nil {
				t.Fatal(err)
			}
			cfg, err := svc.GetMaintenanceWindow(testOpsDB)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.NextRunAt != nil {
				t.Errorf("next run %v for a database the updater skips", cfg.NextRunAt)
			}
		})
	}
}
