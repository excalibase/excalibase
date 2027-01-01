//go:build integration

package handler

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/abuse"
	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/service"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

func revFixture(t *testing.T) *releaseFixture {
	f := newReleaseFixture(t)
	return f
}

// age makes every note look untouched for that long.
func (f *releaseFixture) age(minutes int) {
	f.t.Helper()
	if _, err := f.store.DB().Exec(`UPDATE due_work SET due_at = clock_timestamp() - interval '1 second', keep_until = CASE WHEN keep_until IS NOT NULL THEN clock_timestamp() + make_interval(mins => 8 - $1) END WHERE kind LIKE 'account_%' AND lease_owner IS NULL`, minutes); err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`UPDATE abuse_suspension_apps SET start_after = start_after - make_interval(mins => $1)`, minutes); err != nil {
		f.t.Fatal(err)
	}
}

func (f *releaseFixture) notes() string {
	f.t.Helper()
	var out string
	if err := f.store.DB().QueryRow(`SELECT COALESCE(string_agg(DISTINCT project_id, ','), '') FROM due_work WHERE kind LIKE 'account_%'`).Scan(&out); err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f *releaseFixture) passOn(on *adminconsole.SuspensionService, minutes int) {
	f.t.Helper()
	f.age(minutes)
	f.runPass(on)
}

func TestAppsOfAProjectDeletedAfterTheReleaseStayStopped(t *testing.T) {
	for name, settledFirst := range map[string]bool{"control, note gone": true, "within the window": false} {
		t.Run(name, func(t *testing.T) {
			f := revFixture(t)
			f.suspend()
			f.release()
			if settledFirst {
				f.passOn(f.suspensions, 9)
			}
			f.deleteProject()
			f.passOn(f.suspensions, 4)
			t.Logf("note %q web=%s api=%s copies=%d", f.notes(), f.app(suspendedApp).Status, f.app(secondSuspendedApp).Status, f.cluster.running())
			if f.cluster.running() != 0 {
				t.Errorf("%d apps run in a project its owner deleted", f.cluster.running())
			}
		})
	}
}

// One app that never starts keeps the note, so the other app is started again whatever happens weeks later.
func TestOneBrokenAppKeepsTheWholeAccountOpenForEver(t *testing.T) {
	f := revFixture(t)
	f.suspend()
	f.release()
	if _, err := f.store.DB().Exec(`UPDATE apps SET status = 'FAILED', doc = doc || '{"status":"FAILED"}' WHERE id = $1`, secondSuspendedApp); err != nil {
		t.Fatal(err)
	}
	f.cluster.PausedReplicas = 0
	broken := errors.New("the image cannot be pulled")
	f.cluster.AppResumeErr = broken
	for range 3 {
		f.passOn(f.suspensions, 60*24*30)
	}
	if f.notes() == "" {
		t.Fatal("the note is gone, the case does not hold")
	}
	f.cluster.AppResumeErr = nil
	f.deleteProject()
	f.passOn(f.suspensions, 60*24*30)
	t.Logf("note %q web=%s api=%s copies=%d", f.notes(), f.app(suspendedApp).Status, f.app(secondSuspendedApp).Status, f.cluster.running())
	if f.cluster.running() != 0 {
		t.Errorf("a month after the release %d apps started in a deleted project", f.cluster.running())
	}
}

// The server of the version before writes no note: a rolling update has both.
func TestANoteIsForgottenWhenTheOlderServerReleasesOrSuspends(t *testing.T) {
	oldRelease := []string{`UPDATE users SET active = true WHERE id = $1`, `DELETE FROM abuse_suspensions WHERE user_id = $1`}
	oldSuspend := []string{`UPDATE users SET active = false WHERE id = $1`, `INSERT INTO abuse_suspensions (user_id, email, reason, reason_code, suspended_at) VALUES ($1, 'x', 'r', 'other', now())`}
	run := func(f *releaseFixture, statements []string) {
		for _, statement := range statements {
			if _, err := f.store.DB().Exec(statement, testAliceID); err != nil {
				f.t.Fatal(err)
			}
		}
	}
	t.Run("suspended by the new, released by the old", func(t *testing.T) {
		f := revFixture(t)
		f.suspend()
		run(f, oldRelease)
		for range 4 {
			f.passOn(f.suspensions, 60)
		}
		f.wantAllOpen()
		if got := f.notes(); got != "" {
			t.Errorf("after 4 passes the note is still there: %s", got)
		}
		calls := len(f.cluster.CallLog())
		f.passOn(f.suspensions, 60)
		t.Logf("one more pass makes %d more cluster calls", len(f.cluster.CallLog())-calls)
	})
	t.Run("released by the new, suspended by the old", func(t *testing.T) {
		f := revFixture(t)
		f.suspend()
		f.release()
		run(f, oldSuspend)
		for range 4 {
			f.passOn(f.suspensions, 60)
		}
		f.wantAllClosed()
		if got := f.notes(); got != "" {
			t.Errorf("after 4 passes the note is still there: %s", got)
		}
	})
}

// While the pass closes, staff releases and suspends again and that server dies right after writing it.
func TestASuspensionMadeDuringThePassKeepsItsNote(t *testing.T) {
	f := revFixture(t)
	f.suspend()
	f.hooks.after["public database port"] = func() {
		f.release()
		if err := f.hstore.AdminConsole.Suspend(context.Background(), adminconsole.Suspension{UserID: testAliceID, Email: "x", Reason: "again", Code: adminconsole.ReasonOther, At: time.Now()}, nil); err != nil {
			t.Error(err)
		}
	}
	f.passOn(f.suspensions, 60)
	t.Logf("note right after the pass: %q", f.notes())
	for range 3 {
		f.passOn(f.suspensions, 60)
	}
	f.wantAllClosed()
}

// mortal dies after a number of writes: nothing it does later lands.
type mortal struct {
	mu   sync.Mutex
	life int
}

var errDead = errors.New("the server is dead")

func (m *mortal) write() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.life == 0 {
		return errDead
	}
	m.life--
	return nil
}

func (m *mortal) dead() bool { m.mu.Lock(); defer m.mu.Unlock(); return m.life == 0 }

type mortalStore struct {
	*pgstore.AdminConsole
	m *mortal
}

func (s mortalStore) FindUser(ctx context.Context, id string) (*adminconsole.UserRef, error) {
	if s.m.dead() {
		return nil, errDead
	}
	return s.AdminConsole.FindUser(ctx, id)
}
func (s mortalStore) Suspend(ctx context.Context, sus adminconsole.Suspension, apps []adminconsole.SuspendedApp) error {
	if err := s.m.write(); err != nil {
		return err
	}
	return s.AdminConsole.Suspend(ctx, sus, apps)
}
func (s mortalStore) Unsuspend(ctx context.Context, id string) error {
	if err := s.m.write(); err != nil {
		return err
	}
	return s.AdminConsole.Unsuspend(ctx, id)
}
func (s mortalStore) RecordSuspendedApps(ctx context.Context, id string, apps []adminconsole.SuspendedApp) error {
	if err := s.m.write(); err != nil {
		return err
	}
	return s.AdminConsole.RecordSuspendedApps(ctx, id, apps)
}
func (s mortalStore) NoteStop(ctx context.Context, id string) error {
	if err := s.m.write(); err != nil {
		return err
	}
	return s.AdminConsole.NoteStop(ctx, id)
}
func (s mortalStore) ForgetSuspendedApp(ctx context.Context, id, p, a string) error {
	if err := s.m.write(); err != nil {
		return err
	}
	return s.AdminConsole.ForgetSuspendedApp(ctx, id, p, a)
}

type mortalApps struct {
	adminconsole.AppControl
	m *mortal
}

func (a mortalApps) StopApp(ctx context.Context, p, id string) (*apphost.App, error) {
	if err := a.m.write(); err != nil {
		return nil, err
	}
	return a.AppControl.StopApp(ctx, p, id)
}
func (a mortalApps) ResumeApp(ctx context.Context, p, id, actor string) (*apphost.App, error) {
	if err := a.m.write(); err != nil {
		return nil, err
	}
	return a.AppControl.ResumeApp(ctx, p, id, actor)
}

type mortalStep struct {
	adminconsole.ServingStep
	m *mortal
}

func (s mortalStep) Stop(ctx context.Context, p string) error {
	if err := s.m.write(); err != nil {
		return err
	}
	return s.ServingStep.Stop(ctx, p)
}
func (s mortalStep) Restore(ctx context.Context, p string) error {
	if err := s.m.write(); err != nil {
		return err
	}
	return s.ServingStep.Restore(ctx, p)
}

func (f *releaseFixture) server(life int) *adminconsole.SuspensionService {
	m := &mortal{life: life}
	console := pgstore.NewAdminConsole(f.store.DB())
	guard := orgguard.New(f.store, console.OwnerSuspendedOrgs).WithSuspendedUsers(console.SuspendedUsers)
	svc := adminconsole.NewSuspensionService(mortalStore{console, m}, mortalApps{f.deploys, m}, f.store)
	for _, step := range []adminconsole.ServingStep{
		service.NewSuspendedSites(f.sites, f.store, guard, nil),
		service.NewSuspendedWorkloads(f.deploys, f.store, guard, nil),
		service.NewSuspendedEndpoints(f.store, f.port, guard, service.NewInProcessOperationClaimer()),
	} {
		svc.AddServingSteps(mortalStep{step, m})
	}
	svc.UseQueue(f.store, fmt.Sprintf("server-%d", time.Now().UnixNano()))
	return svc
}

var revActor = adminconsole.Actor{ID: platformAdminID}

func TestKilledAfterEveryWriteOnARealDatabase(t *testing.T) {
	for _, releasing := range []bool{false, true} {
		for life := 1; life <= 22; life += 1 {
			t.Run(fmt.Sprintf("release %v after write %d", releasing, life), func(t *testing.T) {
				killedAfterAWrite(t, releasing, life)
			})
		}
	}
}

func killedAfterAWrite(t *testing.T, releasing bool, life int) {
	t.Helper()
	f := revFixture(t)
	if releasing {
		f.suspend()
		_, _ = f.server(life).Unsuspend(context.Background(), revActor, testAliceID, "ok")
	} else {
		_, _ = f.server(life).Suspend(context.Background(), revActor, testAliceID, adminconsole.Reason{Text: "abuse", Code: adminconsole.ReasonOther})
	}
	next := f.server(-1)
	f.passOn(next, 3)
	f.passOn(next, 9)
	if releasing {
		f.wantAllOpen()
	} else {
		f.wantAllClosed()
	}
	if got := f.notes(); got != "" {
		t.Errorf("note left: %s", got)
	}
}

func TestTwoServersAndAClickAtTheSameMoment(t *testing.T) {
	for round := range 12 {
		t.Run(fmt.Sprint(round), func(t *testing.T) {
			f := revFixture(t)
			releaseLast := round%2 == 0
			if releaseLast {
				_, _ = f.server(1+round).Suspend(context.Background(), revActor, testAliceID, adminconsole.Reason{Text: "abuse", Code: adminconsole.ReasonOther})
			} else {
				f.suspend()
				_, _ = f.server(1+round).Unsuspend(context.Background(), revActor, testAliceID, "ok")
			}
			one, two, three := f.server(-1), f.server(-1), f.server(-1)
			f.age(3)
			var wg sync.WaitGroup
			wg.Add(3)
			go func() { defer wg.Done(); one.FinishUnsettled(context.Background()) }()
			go func() { defer wg.Done(); two.FinishUnsettled(context.Background()) }()
			go func() {
				defer wg.Done()
				time.Sleep(time.Duration(round) * 3 * time.Millisecond)
				if releaseLast {
					_, _ = three.Unsuspend(context.Background(), revActor, testAliceID, "ok")
				} else {
					_, _ = three.Suspend(context.Background(), revActor, testAliceID, adminconsole.Reason{Text: "abuse", Code: adminconsole.ReasonOther})
				}
			}()
			wg.Wait()
			f.waitIdle()
			f.passOn(one, 3)
			f.passOn(two, 9)
			if releaseLast {
				f.wantAllOpen()
			} else {
				f.wantAllClosed()
			}
		})
	}
}

func TestAnAppItsOwnerPausedStaysPausedAndADatabaseAwayStopsNothing(t *testing.T) {
	f := revFixture(t)
	f.suspend()
	f.release()
	if _, err := f.deploys.PauseApp(context.Background(), suspendedProject, suspendedApp); err != nil {
		t.Fatal(err)
	}
	t.Logf("after the owner's pause, before the pass: copies %v", f.cluster.copies)
	f.passOn(f.suspensions, 4)
	t.Logf("after the pass: copies %v", f.cluster.copies)
	if got := f.app(suspendedApp).Status; got != apphost.StatusStopped {
		t.Errorf("the owner's pause was undone: %s", got)
	}
	f.hstore.findErr = errors.New("the database is away")
	f.passOn(f.suspensions, 9)
	if f.app(suspendedApp).Status != apphost.StatusStopped || f.app(secondSuspendedApp).Status != apphost.StatusRunning || f.notes() == "" {
		t.Errorf("with the database away: %s %s, note %q", f.app(suspendedApp).Status, f.app(secondSuspendedApp).Status, f.notes())
	}
	f.hstore.findErr = nil
	f.passOn(f.suspensions, 9)
	if f.notes() != "" || f.app(suspendedApp).Status != apphost.StatusStopped {
		t.Errorf("after it came back: note %q, app %s", f.notes(), f.app(suspendedApp).Status)
	}
}

// An app the platform stops for loading outside code, after the release, must stay stopped.
func TestAnAppThePlatformStoppedAfterTheReleaseStaysStopped(t *testing.T) {
	f := revFixture(t)
	f.deploys.SetProxyGuard(abuse.NewAppGuard(nil)) // as cmd/server wires it
	f.suspend()
	f.release()
	if _, err := f.store.DB().Exec(`UPDATE app_deploys SET config = jsonb_set(config, '{env}', '[{"name":"LD_PRELOAD","kind":"literal","value":"/tmp/x.so"}]') WHERE app_id = $1`, suspendedApp); err != nil {
		t.Fatal(err)
	}
	var spec string
	_ = f.store.DB().QueryRow(`SELECT string_agg(status || ' ' || (spec->>'env'), ' | ') FROM app_deploys WHERE app_id = $1`, suspendedApp).Scan(&spec)
	t.Logf("app %s, deploys %s", f.app(suspendedApp).Status, spec)
	found, stopped, err := f.deploys.StopAppLoadingCode(context.Background(), suspendedProject, suspendedApp)
	if err != nil || !stopped {
		t.Fatalf("not stopped by the platform: %v %v %v", found, stopped, err)
	}
	f.passOn(f.suspensions, 4)
	if got := f.app(suspendedApp).Status; got != apphost.StatusStopped {
		t.Errorf("the platform stopped it, the pass made it %s", got)
	}
}

var _ = domain.Free
