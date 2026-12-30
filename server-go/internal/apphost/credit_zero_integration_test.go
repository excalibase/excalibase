//go:build integration

package apphost_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// zeroGateFor: a Free plan of 8 vCPU, whose allowance is 1 vCPU / 1 GiB, with the credit check wired as the platform wires it.
func zeroGateFor() *planbudget.Gate {
	free := config.PlanNumbers{
		CPUMilli: 8000, MemoryMiB: 1 << 20, DiskGiB: 1000, MaxProjects: 50, MaxServices: 100,
		AllowanceCPUMilli: 1000, AllowanceMemoryMiB: 1024, AllowanceDiskGiB: 100,
	}
	gate := planbudget.NewGate(func(context.Context) bool { return true }, config.PlanBudgetConfig{Free: free, Standard: free})
	gate.SetZeroCheck(planbudget.CreditUsedUp)
	return gate
}

// creditFixture is a FREE org whose credit account holds `balance` micro-dollars, on stores that
// admit through zeroGateFor. Standard-sized apps are 1 vCPU / 1 GiB per replica.
func newCreditFixture(t *testing.T, name string, balance int64) budgetFixture {
	t.Helper()
	f := newBudgetFixture(t, name, 100000)
	org := "org-" + name
	if _, err := sharedDB.Exec(`UPDATE orgs SET tier = 'FREE' WHERE id = $1`, org); err != nil {
		t.Fatal(err)
	}
	if _, err := sharedDB.Exec(`INSERT INTO credit_accounts (org_id, balance_micros) VALUES ($1, $2)`, org, balance); err != nil {
		t.Fatal(err)
	}
	// the owner accepted the credit terms, so an empty account is a credit that was used up.
	if _, err := sharedDB.Exec(`INSERT INTO credit_terms_acceptances (user_id, terms_version, accepted_at) VALUES ($1, 'v1', now())`, "usr-"+name); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f budgetFixture) useGate(gate *planbudget.Gate) {
	f.apps.SetPlanBudget(gate)
	f.deploys.SetPlanBudget(gate)
}

func isCreditRefusal(err error) bool {
	var refusal *planbudget.Refusal
	return errors.As(err, &refusal) && refusal.CreditExhausted
}

// R12 and the refusals at $0, for apps, through the real store: an org at $0 that is over its allowance.
func TestAtZeroAnAppOverTheAllowanceCanStillShrinkPauseAndDeleteButNotGrowOrStart(t *testing.T) {
	f := newCreditFixture(t, "czapp", 0)
	big := f.add(t, "big", 2, apphost.StatusRunning)
	pausing := f.add(t, "pausing", 1, apphost.StatusRunning)
	doomed := f.add(t, "doomed", 1, apphost.StatusRunning)
	asleep := f.add(t, "asleep", 1, apphost.StatusStopped)
	f.useGate(zeroGateFor())

	if err := f.apps.Create(sampleApp(f.project, "late", "late"), 100); !isCreditRefusal(err) {
		t.Fatalf("a new app at $0 over the allowance: %v", err)
	}
	up := *big
	up.Replicas = 3
	if err := f.apps.Update(&up, big.Version); !isCreditRefusal(err) {
		t.Fatalf("scaling up: %v", err)
	}
	if _, err := f.apps.Transition(f.project, asleep.ID, []string{apphost.StatusStopped}, apphost.StatusResuming); !isCreditRefusal(err) {
		t.Fatalf("starting a stopped app over the allowance: %v", err)
	}

	down := *big
	down.Replicas = 1
	if err := f.apps.Update(&down, big.Version); err != nil {
		t.Errorf("scale down was refused: %v", err)
	}
	if _, err := f.apps.Transition(f.project, pausing.ID, []string{apphost.StatusRunning}, apphost.StatusPausing); err != nil {
		t.Errorf("pause was refused: %v", err)
	}
	if _, err := f.apps.Transition(f.project, doomed.ID, []string{apphost.StatusRunning}, apphost.StatusDeleting); err != nil {
		t.Errorf("delete was refused: %v", err)
	}
	if err := f.apps.Delete(f.project, doomed.ID); err != nil {
		t.Errorf("removing the record was refused: %v", err)
	}
}

func TestCreditAddedLetsTheSameStepsThrough(t *testing.T) {
	f := newCreditFixture(t, "czback", 0)
	f.add(t, "live", 1, apphost.StatusRunning)
	asleep := f.add(t, "asleep", 1, apphost.StatusStopped)
	f.useGate(zeroGateFor())
	if _, err := f.apps.Transition(f.project, asleep.ID, []string{apphost.StatusStopped}, apphost.StatusResuming); !isCreditRefusal(err) {
		t.Fatalf("at $0: %v", err)
	}
	if _, err := sharedDB.Exec(`UPDATE credit_accounts SET balance_micros = 5000000 WHERE org_id = $1`, "org-czback"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.apps.Transition(f.project, asleep.ID, []string{apphost.StatusStopped}, apphost.StatusResuming); err != nil {
		t.Fatalf("with credit the start fits the plan: %v", err)
	}
}

func TestAtZeroAnAppThatFitsTheAllowanceIsAdmittedAndTheNextOneIsNot(t *testing.T) {
	f := newCreditFixture(t, "czfit", 0)
	f.useGate(zeroGateFor())
	if err := f.apps.Create(sampleApp(f.project, "first", "first"), 100); err != nil {
		t.Fatalf("one 1 vCPU / 1 GiB app is exactly the free allowance: %v", err)
	}
	if err := f.apps.Create(sampleApp(f.project, "second", "second"), 100); !isCreditRefusal(err) {
		t.Fatalf("a second one is over it: %v", err)
	}
}

// Start app in Studio answers before the app has started, so the refusal the real store makes is read from the app.
func TestAtZeroAStartInTheBackgroundRecordsTheCreditOnTheApp(t *testing.T) {
	f := newCreditFixture(t, "czstart", 0)
	f.add(t, "live", 1, apphost.StatusRunning)
	asleep := f.add(t, "asleep", 1, apphost.StatusStopped)
	f.useGate(zeroGateFor())
	instances := fakestore.NewInstances()
	instances.Items[f.project] = &domain.DatabaseInstance{ProjectID: f.project, Namespace: "ns-czstart"}
	deploys := service.NewAppDeployService(f.apps, f.deploys, k8s.NewMockClient(), instances, nil, k8s.AppRenderOptions{})

	if _, err := deploys.ResumeAppInBackground(context.Background(), f.project, asleep.ID, "dev"); err != nil {
		t.Fatal(err)
	}
	var got *apphost.App
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		app, err := f.apps.Get(f.project, asleep.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got = app; got.LifecycleFailure != nil || time.Now().After(deadline) {
			break
		}
	}
	if got.Status != apphost.StatusStopped || got.LifecycleFailure == nil ||
		!strings.HasPrefix(got.LifecycleFailure.Reason, "your credit is used up") {
		t.Fatalf("status %s, failure %+v; want paused with the credit named", got.Status, got.LifecycleFailure)
	}
}
