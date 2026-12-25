//go:build integration

package service

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1297: a run left unexplained is explained later by the project's own database, asked as the app role.
func TestPlanMigrations_AsksARealDatabaseAboutAnUnexplainedRun(t *testing.T) {
	env := newRunnerEnv(t)
	svc := env.pod("pod-a")
	var id, identity string
	err := env.app.QueryRow(`SELECT pg_current_xact_id()::text,
		(SELECT system_identifier FROM pg_control_system())::text || '/' ||
		substr(pg_walfile_name(pg_current_wal_lsn()), 1, 8) || '/' ||
		(SELECT oid FROM pg_database WHERE datname = current_database())::text`).Scan(&id, &identity)
	if err != nil {
		t.Fatal(err)
	}
	record := domain.MigrationRecord{ProjectID: migGuardProject, ID: "mig-1", Version: "V1", Status: migrationStatusFailed,
		OutcomeUnknown: true, TransactionID: id, TransactionDatabase: identity}
	if _, err := env.table.Insert(context.Background(), record); err != nil {
		t.Fatal(err)
	}

	plan, err := svc.PlanMigrations(context.Background(), migGuardProject, []domain.MigrationRequest{{Version: "V1", SQL: "SELECT 1"}})

	if err != nil || plan[0].State == domain.MigrationOutcomeUnknown {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
	if got, _ := env.table.Get(context.Background(), migGuardProject, "mig-1"); got.Status != migrationStatusApplied || got.OutcomeUnknown {
		t.Errorf("record = %+v", got)
	}
}
