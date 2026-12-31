package service

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type studioOrder struct {
	from []string
	to   string
	ask  func(*PauseService) (bool, error)
}

// studioOrders are the ways in that answer 202 and go on afterwards. TestEveryStudioOrderIsListed keeps it whole.
var studioOrders = map[string]studioOrder{
	"StartPause": {[]string{"ACTIVE", "PAUSING"}, "PAUSED", func(s *PauseService) (bool, error) {
		return s.StartPause(context.Background(), "b", domain.PauseReasonManual, nil)
	}},
	"StartPauseForDeletion": {[]string{"ACTIVE", "PAUSING"}, "PAUSED", func(s *PauseService) (bool, error) {
		return s.StartPauseForDeletion(context.Background(), "b", noApps, nil)
	}},
	"StartResume": {[]string{"PAUSED", "RESUMING", "PAUSING"}, "ACTIVE", func(s *PauseService) (bool, error) {
		return s.StartResume(context.Background(), "b", nil)
	}},
	"StartResumeDroppingDeletion": {[]string{"PAUSED", "RESUMING"}, "ACTIVE", func(s *PauseService) (bool, error) {
		return s.StartResumeDroppingDeletion(context.Background(), "b", nil)
	}},
}

// Whatever the project went through before, an order answered 202 is finished within a minute, also when it found
// no free place or its server died right after the answer.
func TestEveryStudioOrderIsFinishedByThePass(t *testing.T) {
	shortPoolWait(t, 150*time.Millisecond)
	for name, order := range studioOrders {
		for _, from := range order.from {
			for _, failures := range []int{0, interruptedTries, 9} {
				for _, end := range []string{"no place", "server dies", "no place, tried a minute ago"} {
					t.Run(fmt.Sprintf("%s from %s after %d failures, %s", name, from, failures, end), func(t *testing.T) {
						t.Parallel()
						finishedByThePass(t, order, from, failures, end)
					})
				}
			}
		}
	}
}

func finishedByThePass(t *testing.T, order studioOrder, from string, failures int, end string) {
	p := &slowPauser{}
	svc, store := pauseBesideService(t, nil, p, nil)
	addProject(t, store, "", "b", "two", from)
	failedBefore(t, store, failures)
	pass, leave := svc, func() {}
	if end == "server dies" {
		svc.SetBackgroundRunner(func(func()) {})
		pass, _ = pauseBesideService(t, nil, p, nil)
		pass.instances = store
	} else {
		leave = fullPlaces(t, svc)
	}
	w := NewInterruptedWork(store, pass, pass, nil)
	if strings.Contains(end, "tried") {
		w.tried["b"] = time.Now()
	}
	if started, err := order.ask(svc); !started || err != nil {
		t.Fatalf("started %t: %v", started, err)
	}
	leave()
	w.now = func() time.Time { return time.Now().Add(interruptedLookEvery + interruptedQuiet) }
	w.RunOnce(context.Background())
	if got, _ := store.FindByProjectID("b"); got.Status != order.to {
		t.Errorf("reads %s %q after %d attempts, and the pass leaves it", got.Status, got.FailureReason, got.PauseAttempts)
	}
}

// failedBefore writes on project b that it was tried so often, just now.
func failedBefore(t *testing.T, store storage.InstanceStore, failures int) {
	t.Helper()
	row, _ := store.FindByProjectID("b")
	row.PauseAttempts, row.PauseLastAttemptAt = failures, &domain.FlexTime{Time: time.Now()}
	if failures > 0 && row.Status != "ACTIVE" {
		row.FailureReason = "it failed"
	}
	if err := store.Update(row); err != nil {
		t.Fatal(err)
	}
}

// An order that is answered before it has run is one of studioOrders, so a new one cannot be forgotten above.
func TestEveryStudioOrderIsListed(t *testing.T) {
	inTurn, resumes := callersOf(t, "startInTurn"), callersOf(t, "startResume")
	for _, name := range slices.Concat(inTurn, resumes) {
		if _, listed := studioOrders[name]; !listed && name != "startResume" {
			t.Errorf("%s answers before it has run: add it to studioOrders", name)
		}
	}
	if len(inTurn) == 0 || len(resumes) == 0 {
		t.Error("the helpers have another name: look for them again")
	}
}

// callersOf names the functions of this package that use the method.
func callersOf(t *testing.T, method string) []string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var callers []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range parsed.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && uses(fn, method) {
				callers = append(callers, fn.Name.Name)
			}
		}
	}
	return callers
}

func uses(fn *ast.FuncDecl, method string) bool {
	found := false
	ast.Inspect(fn, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		found = found || ok && sel.Sel.Name == method
		return !found
	})
	return found
}

// Ten orders behind one that hangs in the pass: they are finished, not kept behind it.
func TestAnOrderLeftToThePassDoesNotWaitForAHangingOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		end := make(chan struct{})
		p := &slowPauser{hang: map[string]chan struct{}{"a": end}}
		svc, store := pauseBesideService(t, nil, p, nil)
		addProject(t, store, "", "a", "one", "PAUSING")
		for i := range 10 {
			addProject(t, store, "", fmt.Sprintf("b%d", i), "two", "RESUMING")
		}
		stop := NewInterruptedWork(store, svc, svc, nil).Start(context.Background())
		time.Sleep(3 * interruptedLookEvery)
		synctest.Wait()
		for i := range 10 {
			if got := projectState(store, fmt.Sprintf("b%d", i)); got != "ACTIVE" {
				t.Errorf("b%d reads %s behind the hanging pause", i, got)
			}
		}
		stop()
		close(end)
		synctest.Wait()
	})
}

// The API's DELETE finds no place: it is recorded and left to the pass as Studio's is, not kept in the memory of a
// server that may stop.
func TestAnAPIDeletionThatFindsNoPlaceIsLeftToThePass(t *testing.T) {
	shortPoolWait(t, 300*time.Millisecond)
	l := newGoesOnLab(t)
	leave := fullPlaces(t, l.pauses)
	err, ended := finishesWithin(5*time.Second, func() error {
		_, err := l.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{})
		return err
	})
	if !ended || !errors.Is(err, ErrDeletionContinues) {
		t.Fatalf("ended %t: %v", ended, err)
	}
	leave()
	looksTwice(l)
	if got := l.row(t); got.Status != string(domain.StatusPendingDeletion) {
		t.Errorf("reads %s %q", got.Status, got.PauseReason)
	}
}

// A wait with an answer due ends before it, with the truth: busy, and nothing is recorded that nobody finishes.
func TestADeletionThatOnlyWaitsIsRefusedBeforeItsAnswerIsDue(t *testing.T) {
	l := newGoesOnLab(t)
	endTurn, err := l.pauses.takeTurn(context.Background(), graceProject, true)
	if err != nil {
		t.Fatal(err)
	}
	defer endTurn()
	err, ended := finishesWithin(5*time.Second, func() error {
		_, err := l.svc.ScheduleDeletion(WaitUntil(context.Background(), time.Now().Add(200*time.Millisecond)), graceProject, DeprovisionOptions{})
		return err
	})
	if !ended || !errors.Is(err, ErrProjectOperationRunning) || errors.Is(err, ErrDeletionContinues) {
		t.Fatalf("ended %t: %v", ended, err)
	}
	if got := l.row(t); got.Status != "ACTIVE" {
		t.Errorf("reads %s", got.Status)
	}
}

// Every way a DELETE takes the project's lease ends its wait for a full pool before the answer is due.
func TestEveryDeletionStopsWaitingForAFullPoolBeforeItsAnswerIsDue(t *testing.T) {
	for name, c := range map[string]struct {
		row func(*domain.DatabaseInstance)
		run func(context.Context, *ProvisioningService) error
	}{
		"a running project":      {func(*domain.DatabaseInstance) {}, scheduleIt},
		"a failed one":           {func(i *domain.DatabaseInstance) { i.Status = "FAILED" }, scheduleIt},
		"one in an open upgrade": {func(i *domain.DatabaseInstance) { i.Status = string(domain.StatusUpgrading) }, scheduleIt},
		"one without a database": {func(i *domain.DatabaseInstance) { i.NoDatabase = true }, scheduleIt},
		"delete now": {func(*domain.DatabaseInstance) {}, func(ctx context.Context, s *ProvisioningService) error {
			return s.DeleteNow(ctx, graceProject, DeprovisionOptions{})
		}},
	} {
		t.Run(name, func(t *testing.T) {
			l := newGoesOnLab(t)
			inst := l.row(t)
			c.row(inst)
			if err := l.store.Update(inst); err != nil {
				t.Fatal(err)
			}
			pool := newStandInPool(1)
			pool.wait = 50 * time.Millisecond
			pool.conns <- struct{}{}
			claims := NewAdvisoryOperationClaimer(pool.lock)
			l.svc.SetOperationClaimer(claims)
			l.pauses.claimer = claims
			err, ended := finishesWithin(6*time.Second, func() error {
				return c.run(WaitUntil(context.Background(), time.Now().Add(200*time.Millisecond)), l.svc)
			})
			if !ended || err == nil {
				t.Errorf("ended %t: %v", ended, err)
			}
		})
	}
}

func scheduleIt(ctx context.Context, s *ProvisioningService) error {
	_, err := s.ScheduleDeletion(ctx, graceProject, DeprovisionOptions{})
	return err
}

// A second DELETE that never got its turn does not say that it goes on when the first one's stop has failed and
// waits for the slow sweep.
func TestADeletionRefusedBesideAFailedOneSaysSo(t *testing.T) {
	l := newGoesOnLab(t)
	inst, asked := l.row(t), time.Now()
	inst.Status, inst.PauseReason, inst.DeletionScheduledAt = "PAUSING", PauseReasonDeletion, &asked
	inst.FailureReason, inst.PauseAttempts = DeletionContinuesNotice, 3
	if err := l.store.Update(inst); err != nil {
		t.Fatal(err)
	}
	endTurn, err := l.pauses.takeTurn(context.Background(), graceProject, true)
	if err != nil {
		t.Fatal(err)
	}
	defer endTurn()
	_, err = l.svc.ScheduleDeletionInBackground(context.Background(), graceProject, DeprovisionOptions{})
	if err == nil || errors.Is(err, ErrDeletionContinues) {
		t.Errorf("answered %v", err)
	}
}

// A project paused long ago after three tries is deleted, and the server stops before it is scheduled.
func TestADeletionOfAPausedProjectIsFinishedWhateverFailedBefore(t *testing.T) {
	l := newGoesOnLab(t)
	inst := l.row(t)
	inst.Status, inst.PauseAttempts = "PAUSED", 3
	if err := l.store.Update(inst); err != nil {
		t.Fatal(err)
	}
	if err := l.svc.recordDeletionRequest(graceProject, DeprovisionOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := l.pauses.PauseForDeletion(context.Background(), graceProject, noApps); err != nil {
		t.Fatal(err)
	}
	looksTwice(l)
	if got := l.row(t); got.Status != string(domain.StatusPendingDeletion) {
		t.Errorf("reads %s after %d attempts", got.Status, got.PauseAttempts)
	}
}

// The count of tries belongs to one order: an idle pause starts it, a further try of a stuck one keeps it, or work
// that stops every server would go on for ever.
func TestOnlyANewOrderStartsTheCountAgain(t *testing.T) {
	counted := func() error { return nil }
	for name, c := range map[string]struct {
		from string
		want int
		run  func(*PauseService) error
	}{
		"an idle pause":        {"ACTIVE", 0, func(s *PauseService) error { return s.PauseIdle(context.Background(), "b", "idle", counted) }},
		"a pause tried again":  {"PAUSING", 3, func(s *PauseService) error { return s.PauseStuck(context.Background(), "b", "manual", counted) }},
		"a resume tried again": {"RESUMING", 3, func(s *PauseService) error { return s.ResumeStuck(context.Background(), "b", counted) }},
	} {
		t.Run(name, func(t *testing.T) {
			p, during := &slowPauser{}, -1
			svc, store := pauseBesideService(t, nil, p, nil)
			p.before = func(string) {
				row, _ := store.FindByProjectID("b")
				during = row.PauseAttempts
			}
			addProject(t, store, "", "b", "two", c.from)
			row, _ := store.FindByProjectID("b")
			row.PauseAttempts = 3
			if err := store.Update(row); err != nil {
				t.Fatal(err)
			}
			if err := c.run(svc); err != nil || during != c.want {
				t.Errorf("%v; the row says %d tries while it runs, want %d", err, during, c.want)
			}
		})
	}
}
