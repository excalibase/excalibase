package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const migPlanProject = "plan-proj"

func planService(t *testing.T, applied ...domain.MigrationRecord) *MigrationService {
	t.Helper()
	dir := t.TempDir()
	store, err := storage.NewFileSystemStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Create(&domain.DatabaseInstance{ProjectID: migPlanProject, Namespace: "ns", Status: "ACTIVE", DBType: domain.PostgreSQL}); err != nil {
		t.Fatal(err)
	}
	history := testHistory(dir)
	for i := range applied {
		applied[i].ProjectID = migPlanProject
		if err := history.Record(context.Background(), time.Unix(int64(1_700_000_000+i), 0), &applied[i]); err != nil {
			t.Fatal(err)
		}
	}
	return NewMigrationService(store, newFakeVault(), history)
}

func appliedRecord(version, sql string) domain.MigrationRecord {
	return domain.MigrationRecord{Version: version, SQL: sql, Status: "APPLIED", Checksum: migrationChecksum(sql)}
}

func TestPlanMigrations_SaysWhichArePendingAppliedOrDrifted(t *testing.T) {
	svc := planService(t, appliedRecord("V1", "CREATE TABLE a (id int)"), appliedRecord("V2", "CREATE TABLE b (id int)"))

	items, err := svc.PlanMigrations(context.Background(), migPlanProject, []domain.MigrationRequest{
		{Version: "V1", Name: "a", SQL: "CREATE TABLE a (id int)"},
		{Version: "V2", Name: "b", SQL: "CREATE TABLE b (id bigint)"},
		{Version: "V3", Name: "c", SQL: "CREATE INDEX c_id ON a (id)"},
	})
	if err != nil {
		t.Fatal(err)
	}
	states := []string{}
	for _, item := range items {
		states = append(states, item.Version+"="+item.State)
	}
	want := []string{"V1=applied", "V2=drifted", "V3=pending"}
	if len(states) != 3 || states[0] != want[0] || states[1] != want[1] || states[2] != want[2] {
		t.Fatalf("got %v want %v", states, want)
	}
	if items[2].Checksum != migrationChecksum("CREATE INDEX c_id ON a (id)") || len(items[2].Advice) != 1 {
		t.Errorf("a pending item carries its checksum and the checker's advice: %+v", items[2])
	}
	if items[1].AppliedChecksum != migrationChecksum("CREATE TABLE b (id int)") {
		t.Errorf("a drifted item names the checksum it was applied with: %+v", items[1])
	}
}

func TestPlanMigrations_ReadsRecordsKeptWithTheShortChecksum(t *testing.T) {
	old := appliedRecord("V1", "CREATE TABLE a (id int)")
	old.Checksum = old.Checksum[:8]
	svc := planService(t, old)

	items, err := svc.PlanMigrations(context.Background(), migPlanProject, []domain.MigrationRequest{{Version: "V1", SQL: "CREATE TABLE a (id int)"}})
	if err != nil || len(items) != 1 || items[0].State != domain.MigrationApplied {
		t.Fatalf("items=%+v err=%v", items, err)
	}
}

func TestPlanMigrations_AFailedAttemptHoldsNoVersion(t *testing.T) {
	failed := appliedRecord("V1", "CREATE TABLE a (id int)")
	failed.Status = "FAILED"
	svc := planService(t, failed)

	items, err := svc.PlanMigrations(context.Background(), migPlanProject, []domain.MigrationRequest{{Version: "V1", SQL: "CREATE TABLE a (id int)"}})
	if err != nil || items[0].State != domain.MigrationPending {
		t.Fatalf("items=%+v err=%v", items, err)
	}
}

func TestPlanMigrations_RefusesAVersionlessOrRepeatedOrEmptyItem(t *testing.T) {
	svc := planService(t)
	for name, items := range map[string][]domain.MigrationRequest{
		"no version": {{SQL: "SELECT 1"}},
		"no sql":     {{Version: "V1"}},
		"repeated":   {{Version: "V1", SQL: "SELECT 1"}, {Version: "V1", SQL: "SELECT 2"}},
	} {
		if _, err := svc.PlanMigrations(context.Background(), migPlanProject, items); !errors.Is(err, ErrMigrationInvalid) {
			t.Errorf("%s: err = %v, want ErrMigrationInvalid", name, err)
		}
	}
}

func TestPlanMigrations_ReadsAVersionWithoutItsSpaces(t *testing.T) {
	svc := planService(t, appliedRecord("V1", "CREATE TABLE a (id int)"))
	items, err := svc.PlanMigrations(context.Background(), migPlanProject, []domain.MigrationRequest{{Version: " V1 ", SQL: "CREATE TABLE a (id int)"}})
	if err != nil || items[0].State != domain.MigrationApplied || items[0].Version != "V1" {
		t.Fatalf("items=%+v err=%v", items, err)
	}
}

func TestPlanMigrations_RefusesAScriptWithTransactionControl(t *testing.T) {
	svc := planService(t)
	_, err := svc.PlanMigrations(context.Background(), migPlanProject, []domain.MigrationRequest{{Version: "V1", SQL: "CREATE TABLE a (id int); COMMIT"}})
	if !errors.Is(err, ErrMigrationInvalid) {
		t.Fatalf("err = %v, want ErrMigrationInvalid", err)
	}
}
