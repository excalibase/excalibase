package adminconsole

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// askStore fails or hangs the question whether the account is still suspended, once it was asked to suspend.
type askStore struct {
	*fakeSuspensions
	suspended bool
	err       error
	hang      bool
}

func (s *askStore) Suspend(ctx context.Context, suspension Suspension, apps []SuspendedApp) error {
	s.suspended = true
	return s.fakeSuspensions.Suspend(ctx, suspension, apps)
}

func (s *askStore) FindUser(ctx context.Context, id string) (*UserRef, error) {
	if s.suspended && s.hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if s.suspended && s.err != nil {
		return nil, s.err
	}
	return s.fakeSuspensions.FindUser(ctx, id)
}

// A stop is reversed by suspending and releasing again; an account left running for abuse is not.
func TestSuspendStopsEverythingWhenItCannotAskWhetherTheAccountWasReleased(t *testing.T) {
	for name, hang := range map[string]bool{"the question fails": false, "the question hangs": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				svc, store, control, _ := newSuspensionFixture()
				svc.store = &askStore{fakeSuspensions: store, err: errors.New("the database is away"), hang: hang}
				step := &stuckStep{}
				svc.AddServingSteps(step)

				result := suspendWithin(t, svc)

				if len(control.paused) != 2 || len(step.stopped) != 2 || len(result.AppsFailed) != 0 || len(result.ServingFailed) != 0 {
					t.Errorf("stopped %v and %v, failed %v %v, want everything stopped", control.paused, step.stopped, result.AppsFailed, result.ServingFailed)
				}
			})
		})
	}
}

// lateControl answers the stop of one app only when told to.
type lateControl struct {
	*fakeControl
	late   string
	answer chan struct{}
}

func (c *lateControl) StopApp(ctx context.Context, projectID, appID string) (*apphost.App, error) {
	if appID == c.late {
		<-c.answer
	}
	return c.fakeControl.StopApp(ctx, projectID, appID)
}

func TestSuspendOpensAgainAStopThatEndsAfterItsLimitOnAReleasedAccount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc, store, control, _ := newSuspensionFixture()
		answer := make(chan struct{})
		svc.apps = &lateControl{fakeControl: control, late: "a1", answer: answer}

		result := suspendWithin(t, svc)
		if len(result.AppsFailed) != 1 {
			t.Fatalf("apps failed = %v, want the hanging one", result.AppsFailed)
		}
		if _, err := svc.Unsuspend(context.Background(), admin, "victim", "appeal"); err != nil {
			t.Fatalf("unsuspend: %v", err)
		}
		control.resumed = nil
		close(answer)
		synctest.Wait()

		if !slices.Equal(control.resumed, []string{"p1/a1"}) || len(store.recorded["victim"]) != 0 {
			t.Errorf("resumed %v after the late stop, recorded %v, want p1/a1 and none", control.resumed, store.recorded["victim"])
		}
	})
}

// releasingControl releases the account while the named app is being stopped.
type releasingControl struct {
	*fakeControl
	during  string
	release func()
}

func (c *releasingControl) StopApp(ctx context.Context, projectID, appID string) (*apphost.App, error) {
	if appID == c.during {
		c.release()
	}
	return c.fakeControl.StopApp(ctx, projectID, appID)
}

func releaseDuring(t *testing.T, appID string, hold CreditHold) (*Result, *fakeControl, *fakeSuspensions) {
	t.Helper()
	svc, store, control, _ := newSuspensionFixture()
	svc.SetCreditHold(hold)
	svc.apps = &releasingControl{fakeControl: control, during: appID, release: func() {
		if err := store.Unsuspend(context.Background(), "victim"); err != nil {
			t.Fatal(err)
		}
	}}
	result, err := svc.Suspend(context.Background(), admin, "victim", Reason{Text: "proxy abuse"})
	if err != nil {
		t.Fatalf("suspend: %v", err)
	}
	return result, control, store
}

type holdsAll struct {
	held bool
	err  error
}

func (h holdsAll) HeldForCredit(context.Context, string, string) (bool, error) {
	return h.held, h.err
}

func TestSuspendDoesNotStartAnAppCreditHoldsWhenItOpensAgain(t *testing.T) {
	_, control, _ := releaseDuring(t, "a1", holdsAll{held: true})

	if len(control.resumed) != 0 {
		t.Errorf("resumed %v, want an app held for credit left stopped", control.resumed)
	}
}

func TestSuspendNamesAnAppWhoseCreditCannotBeReadWhenItOpensAgain(t *testing.T) {
	result, control, store := releaseDuring(t, "a1", holdsAll{err: errors.New("the database is away")})

	if len(control.resumed) != 0 || len(store.recorded["victim"]) == 0 {
		t.Errorf("resumed %v, recorded %v, want none started and the app kept", control.resumed, store.recorded["victim"])
	}
	if len(result.AppsFailed) == 0 || !strings.Contains(result.AppsFailed[0].Reason, "could not be started again") ||
		strings.Contains(result.AppsFailed[0].Reason, "suspend the account") {
		t.Errorf("apps failed = %v, want a1 named, with no click asked for", result.AppsFailed)
	}
}

// A paused app is its owner's to start: the release never does, and neither does the suspension.
func TestSuspendStartsNoPausedAppWhenTheAccountIsReleased(t *testing.T) {
	_, control, _ := releaseDuring(t, "a2", holdsAll{})

	if slices.Contains(control.resumed, "p1/a2") {
		t.Errorf("resumed %v, want the paused app left paused", control.resumed)
	}
}

// releasingStep releases the account while it stops, and cannot bring back what it stopped.
type releasingStep struct {
	release func()
}

func (releasingStep) Name() string { return "sites" }
func (s releasingStep) Stop(context.Context, string) error {
	s.release()
	return nil
}
func (releasingStep) Restore(context.Context, string) error { return errors.New("the router is down") }

func TestSuspendNamesAStepItCannotOpenAgainAndStillStartsTheApps(t *testing.T) {
	svc, store, control, _ := newSuspensionFixture()
	svc.AddServingSteps(releasingStep{release: func() {
		if err := store.Unsuspend(context.Background(), "victim"); err != nil {
			t.Fatal(err)
		}
	}})

	result, err := svc.Suspend(context.Background(), admin, "victim", Reason{Text: "proxy abuse"})

	if err != nil {
		t.Fatalf("suspend: %v", err)
	}
	if len(result.ServingFailed) == 0 || !strings.Contains(result.ServingFailed[0].Reason, "could not be started again") ||
		!strings.Contains(result.ServingFailed[0].Reason, "the router is down") || strings.Contains(result.ServingFailed[0].Reason, "suspend the account") {
		t.Errorf("serving failed = %v, want the step named, with no click asked for", result.ServingFailed)
	}
	if !slices.Contains(control.resumed, "p1/a1") {
		t.Errorf("resumed %v, want the project's app started although the step could not be opened", control.resumed)
	}
}

// fullStore cannot write the apps to start once the account is released.
type fullStore struct{ *fakeSuspensions }

func (s *fullStore) RecordSuspendedApps(ctx context.Context, userID string, apps []SuspendedApp) error {
	if user, err := s.FindUser(ctx, userID); err != nil || !user.Suspended {
		return errors.New("no space left on device")
	}
	return s.fakeSuspensions.RecordSuspendedApps(ctx, userID, apps)
}

func TestSuspendStartsAnAppAgainEvenWhenItsRowCannotBeWritten(t *testing.T) {
	svc, store, control, _ := newSuspensionFixture()
	svc.store = &fullStore{store}
	svc.apps = &releasingControl{fakeControl: control, during: "a1", release: func() {
		if err := store.Unsuspend(context.Background(), "victim"); err != nil {
			t.Fatal(err)
		}
	}}

	if _, err := svc.Suspend(context.Background(), admin, "victim", Reason{Text: "proxy abuse"}); err != nil {
		t.Fatalf("suspend: %v", err)
	}

	if !slices.Contains(control.resumed, "p1/a1") {
		t.Errorf("resumed %v, want p1/a1 started although its row could not be written", control.resumed)
	}
}

// Telling the admin of a released account to suspend it again would close a customer.
func TestSuspendSaysTheAccountWasReleasedWhenAStopHangsPastItsLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc, store, control, _ := newSuspensionFixture()
		answer := make(chan struct{})
		defer close(answer)
		late := &lateControl{fakeControl: control, late: "a1", answer: answer}
		svc.apps = &releasedThenHung{late: late, store: store}

		result := suspendWithin(t, svc)

		if len(result.AppsFailed) == 0 || !strings.Contains(result.AppsFailed[0].Reason, "released") ||
			strings.Contains(result.AppsFailed[0].Reason, "suspend the account again") {
			t.Errorf("apps failed = %v, want a1 named as released, with no advice to suspend again", result.AppsFailed)
		}
	})
}

// releasedThenHung releases the account as the late app's stop begins, which then does not answer.
type releasedThenHung struct {
	late  *lateControl
	store *fakeSuspensions
}

func (c *releasedThenHung) StopApp(ctx context.Context, projectID, appID string) (*apphost.App, error) {
	if appID == c.late.late {
		if err := c.store.Unsuspend(ctx, "victim"); err != nil {
			return nil, err
		}
	}
	return c.late.StopApp(ctx, projectID, appID)
}

func (c *releasedThenHung) ResumeApp(ctx context.Context, projectID, appID, actor string) (*apphost.App, error) {
	return c.late.ResumeApp(ctx, projectID, appID, actor)
}
