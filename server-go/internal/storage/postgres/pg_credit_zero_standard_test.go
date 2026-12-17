//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/creditzero"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
)

// standardZeroGate: a Standard plan whose allowance is nothing (every vCPU is billed), beside the free plan.
func standardZeroGate() *planbudget.Gate {
	free := config.PlanNumbers{
		CPUMilli: 5000, MemoryMiB: 10240, DiskGiB: 100, MaxProjects: 50, MaxServices: 50,
		AllowanceCPUMilli: 1000, AllowanceMemoryMiB: 1024, AllowanceDiskGiB: 20,
	}
	standard := config.PlanNumbers{CPUMilli: 20000, MemoryMiB: 40960, DiskGiB: 500, MaxProjects: 50, MaxServices: 50}
	gate := planbudget.NewGate(func(context.Context) bool { return true }, config.PlanBudgetConfig{Free: free, Standard: standard})
	gate.SetZeroCheck(planbudget.CreditUsedUp)
	return gate
}

// standardOrgAtZero is a STANDARD org that held credit, runs a database, and has spent it all.
func standardOrgAtZero(t *testing.T, person string) (*Store, string) {
	t.Helper()
	store := testStore(t)
	store.SetPlanBudget(standardZeroGate())
	org := creditPerson(t, store, person)
	if _, err := store.seed().Exec(`UPDATE orgs SET tier = 'STANDARD' WHERE id = $1`, org); err != nil {
		t.Fatal(err)
	}
	fund(t, store, org, 5)
	return store, org
}

func TestAStandardOrgWithNoCreditLeftIsAtZero(t *testing.T) {
	store, org := standardOrgAtZero(t, "sz1")
	zero := NewCreditZeroStore(store)
	ctx := context.Background()
	if got, err := zero.Org(ctx, org); err != nil || got.AtZero || got.Tier != "STANDARD" {
		t.Fatalf("with credit: %v %+v", err, got)
	}
	drain(t, store, org)
	got, err := zero.Org(ctx, org)
	if err != nil || !got.AtZero {
		t.Fatalf("a STANDARD org with an empty account is at zero: %v %+v", err, got)
	}
	if info, err := zero.OrgZero(ctx, org); err != nil || !info.AtZero {
		t.Fatalf("Studio shows it at zero: %v %+v", err, info)
	}
}

func TestAStandardOrgAtZeroHasItsGrowthRefusedAtOnce(t *testing.T) {
	store, org := standardOrgAtZero(t, "sz2")
	newDatabase(t, store, "proj-sz2-a", org)
	drain(t, store, org)
	if err := store.Create(instanceRow("proj-sz2-b", org)); !isCreditRefusal(err) {
		t.Fatalf("a create at $0 over a zero allowance: %v", err)
	}
	fund(t, store, org, 5)
	if err := store.Create(instanceRow("proj-sz2-b", org)); err != nil {
		t.Fatalf("with credit the same create fits the plan: %v", err)
	}
}

func TestHeldForCreditCoversAStandardOrgAtZero(t *testing.T) {
	store, org := standardOrgAtZero(t, "sz3")
	newDatabase(t, store, "proj-sz3", org)
	zero := NewCreditZeroStore(store)
	ctx := context.Background()
	if err := zero.RecordPause(ctx, org, creditzero.Paused{Kind: creditzero.KindApp, ProjectID: "proj-sz3", ServiceID: "a1"}); err != nil {
		t.Fatal(err)
	}
	drain(t, store, org)
	if held, err := zero.HeldForCredit(ctx, "proj-sz3", "a1"); err != nil || !held {
		t.Fatalf("an app credit paused stays paused for a STANDARD org at zero: %v %v", held, err)
	}
}

// A STANDARD allowance is nothing: after the grace every running service pauses, newest first, and credit resumes them.
func TestEndToEndAStandardOrgAtZeroPausesEverythingAfterTheGraceAndResumesOnCredit(t *testing.T) {
	store, org := standardOrgAtZero(t, "sz4")
	newDatabase(t, store, "proj-sz4", org)
	ageDatabase(t, store, "proj-sz4", 30*24*time.Hour)
	addApp(t, store, "proj-sz4", "app-old", "ACTIVE", 1, 20*24*time.Hour)
	addApp(t, store, "proj-sz4", "app-new", "ACTIVE", 1, 1*24*time.Hour)
	drain(t, store, org)

	work := &pauseApplying{store: store}
	enforcer := zeroEnforcer(store, work, standardZeroGate())
	ctx := context.Background()
	if err := enforcer.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	var marks int
	if err := store.db.QueryRow(`SELECT count(*) FROM credit_zero_orgs WHERE org_id = $1`, org).Scan(&marks); err != nil || marks != 1 {
		t.Fatalf("the grace period starts for a STANDARD org: %d %v", marks, err)
	}
	if len(work.calls) != 0 {
		t.Fatalf("nothing pauses inside the grace: %v", work.calls)
	}
	if _, err := store.seed().Exec(`UPDATE credit_zero_orgs SET since = now() - interval '7 days 1 minute' WHERE org_id = $1`, org); err != nil {
		t.Fatal(err)
	}
	warnedLongAgo(t, store)
	if err := enforcer.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	after, err := planbudget.OrgUsage(ctx, store.db, org)
	if err != nil {
		t.Fatal(err)
	}
	if after.CPUMilli != 0 || after.MemoryBytes != 0 {
		t.Fatalf("a zero allowance leaves no compute running: %dm %d MiB (calls %v)", after.CPUMilli, after.MemoryBytes>>20, work.calls)
	}
	paused := len(work.calls)
	fund(t, store, org, 5)
	work.calls = nil
	if err := enforcer.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if rows, _ := NewCreditZeroStore(store).Paused(ctx, org); len(rows) != 0 || len(work.calls) != paused {
		t.Fatalf("credit resumes exactly what it paused: rows %+v, calls %v, paused %d", rows, work.calls, paused)
	}
}

// Control: a STANDARD org that still has credit is left alone, whatever it runs.
func TestAStandardOrgWithCreditIsNeverPaused(t *testing.T) {
	store, org := standardOrgAtZero(t, "sz5")
	newDatabase(t, store, "proj-sz5", org)
	addApp(t, store, "proj-sz5", "app-a", "ACTIVE", 1, 1*24*time.Hour)
	work := &pauseApplying{store: store}
	enforcer := zeroEnforcer(store, work, standardZeroGate())
	if err := enforcer.Pass(context.Background()); err != nil || len(work.calls) != 0 {
		t.Fatalf("%v %v", err, work.calls)
	}
}
