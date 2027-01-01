//go:build integration

package handler

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/service"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// stepStates remembers for each serving step whether what landed last closed or opened it.
type stepStates struct {
	mu     sync.Mutex
	closed map[string]bool
}

type watchedStep struct {
	mortalStep
	seen *stepStates
}

func (s watchedStep) landed(closed bool, err error) error {
	if err == nil {
		s.seen.mu.Lock()
		defer s.seen.mu.Unlock()
		s.seen.closed[s.Name()] = closed
	}
	return err
}
func (s watchedStep) Stop(ctx context.Context, p string) error {
	return s.landed(true, s.mortalStep.Stop(ctx, p))
}
func (s watchedStep) Restore(ctx context.Context, p string) error {
	return s.landed(false, s.mortalStep.Restore(ctx, p))
}

// productionSteps are the serving steps by constructor; suspension_steps_wired_test.go fails when one is wired that is not here.
func (f *releaseFixture) productionSteps(guard *orgguard.Guard) map[string]adminconsole.ServingStep {
	return map[string]adminconsole.ServingStep{
		"NewSuspendedSites":     service.NewSuspendedSites(f.sites, f.store, guard, nil),
		"NewSuspendedWorkloads": service.NewSuspendedWorkloads(f.deploys, f.store, guard, nil),
		"NewSuspendedEndpoints": service.NewSuspendedEndpoints(f.store, f.port, guard, service.NewInProcessOperationClaimer()),
	}
}

func (f *releaseFixture) guardServer(life int, seen *stepStates) (*adminconsole.SuspensionService, *mortal, int) {
	m := &mortal{life: life}
	console := pgstore.NewAdminConsole(f.store.DB())
	guard := orgguard.New(f.store, console.OwnerSuspendedOrgs).WithSuspendedUsers(console.SuspendedUsers)
	svc := adminconsole.NewSuspensionService(mortalStore{console, m}, mortalApps{f.deploys, m}, f.store)
	steps := f.productionSteps(guard)
	for _, name := range slices.Sorted(maps.Keys(steps)) {
		svc.AddServingSteps(watchedStep{mortalStep{steps[name], m}, seen})
	}
	svc.UseQueue(f.store, fmt.Sprintf("server-%d", time.Now().UnixNano()))
	return svc, m, len(steps)
}

// passUntilIdle lets the minutes pass, runs one pass and waits until it holds no row.
func (f *releaseFixture) passUntilIdle(on *adminconsole.SuspensionService, minutes int) {
	f.t.Helper()
	f.age(minutes)
	f.runPass(on)
}

// The server dies after every single write of a suspension and of a release, as many as there are. Minutes later the
// account is what its standing asks for, with no click. A step wired anywhere and unknown here is red in
// TestEveryServingStepIsOneTheServerIsKilledAround.
func TestSuspensionIsFinishedAfterADeathAtEveryStep(t *testing.T) {
	for _, releasing := range []bool{false, true} {
		for life, writes := 1, 1; life <= writes; life++ {
			t.Run(fmt.Sprintf("release %v, dies after write %d", releasing, life), func(t *testing.T) {
				diesAfterAWrite(t, releasing, life, &writes)
			})
		}
	}
}

func diesAfterAWrite(t *testing.T, releasing bool, life int, writes *int) {
	t.Helper()
	f := revFixture(t)
	seen := &stepStates{closed: map[string]bool{}}
	if releasing {
		f.suspend()
	}
	if life == 1 {
		*writes = writesOfOneClick(t, releasing)
	}
	svc, _, steps := f.guardServer(life, seen)
	clickStanding(svc, releasing)
	next, _, _ := f.guardServer(-1, seen)
	f.passUntilIdle(next, 3)
	f.passUntilIdle(next, 9)
	if len(killedSteps) != steps || len(seen.closed) != steps {
		t.Errorf("%d steps wired, %d here, %d touched", len(killedSteps), steps, len(seen.closed))
	}
	for name, closed := range seen.closed {
		if closed == releasing {
			t.Errorf("%s ends closed = %v", name, closed)
		}
	}
	if releasing {
		f.wantAllOpen()
	} else {
		f.wantAllClosed()
	}
	if got := f.notes(); got != "" {
		t.Errorf("note left: %s", got)
	}
}

func clickStanding(on *adminconsole.SuspensionService, releasing bool) {
	if releasing {
		_, _ = on.Unsuspend(context.Background(), revActor, testAliceID, "ok")
		return
	}
	_, _ = on.Suspend(context.Background(), revActor, testAliceID, adminconsole.Reason{Text: "abuse", Code: adminconsole.ReasonOther})
}

// writesOfOneClick is how many writes a click that nothing disturbs makes: there are that many to die after.
func writesOfOneClick(t *testing.T, releasing bool) int {
	t.Helper()
	whole := revFixture(t)
	if releasing {
		whole.suspend()
	}
	svc, m, _ := whole.guardServer(-1, &stepStates{closed: map[string]bool{}})
	clickStanding(svc, releasing)
	for _, name := range killedSteps {
		if _, known := whole.productionSteps(nil)[name]; !known {
			t.Errorf("%s is wired and this test does not kill the server around it", name)
		}
	}
	return -1 - m.life
}
