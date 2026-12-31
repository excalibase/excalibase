package adminconsole

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// stuckControl never answers for one app, and does not look at the context, as a lifecycle stop does not.
type stuckControl struct {
	*fakeControl
	stuck   string
	release chan struct{}
}

func (c *stuckControl) StopApp(ctx context.Context, projectID, appID string) (*apphost.App, error) {
	if appID == c.stuck {
		<-c.release
		return nil, nil
	}
	return c.fakeControl.StopApp(ctx, projectID, appID)
}

type stuckStep struct {
	stuck   bool
	crash   bool
	release chan struct{}
	stopped []string
}

func (*stuckStep) Name() string { return "sites" }

func (s *stuckStep) Stop(_ context.Context, projectID string) error {
	if s.crash {
		panic("boom")
	}
	if s.stuck {
		<-s.release
		return nil
	}
	s.stopped = append(s.stopped, projectID)
	return nil
}

func (*stuckStep) Restore(context.Context, string) error { return nil }

// The limit tests run on synctest's clock, so the minutes of the limit pass at once.
func suspendWithin(t *testing.T, svc *SuspensionService) *Result {
	t.Helper()
	got := make(chan *Result, 1)
	go func() {
		result, err := svc.Suspend(context.Background(), admin, "victim", Reason{Text: "proxy abuse"})
		if err != nil {
			t.Errorf("suspend: %v", err)
		}
		got <- result
	}()
	select {
	case result := <-got:
		return result
	case <-time.After(24 * time.Hour):
		t.Fatal("the suspension waits without an end")
		return nil
	}
}

func TestSuspendReportsAnAppStopThatDoesNotAnswerAndStopsTheRest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc, _, control, _ := newSuspensionFixture()
		release := make(chan struct{})
		defer close(release)
		step := &stuckStep{}
		svc.AddServingSteps(step)
		owned, err := svc.store.OwnedApps(context.Background(), "victim")
		if err != nil {
			t.Fatal(err)
		}
		stuck := appsThatMayRun(owned)[0].AppID
		svc.apps = &stuckControl{fakeControl: control, stuck: stuck, release: release}

		result := suspendWithin(t, svc)

		if len(result.AppsFailed) != 1 || result.AppsFailed[0].AppID != stuck ||
			!strings.Contains(result.AppsFailed[0].Reason, "may still be under way") || strings.Contains(result.AppsFailed[0].Reason, "again to finish") {
			t.Errorf("apps failed = %v, want %s reported, with no click asked for", result.AppsFailed, stuck)
		}
		if len(result.AppsStopped) != len(appsThatMayRun(owned))-1 || len(step.stopped) == 0 {
			t.Errorf("apps stopped %v, sites closed %v, want all the others", result.AppsStopped, step.stopped)
		}
	})
}

func TestSuspendReportsAStepThatDoesNotAnswerAndRunsTheOthers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc, _, _, _ := newSuspensionFixture()
		release := make(chan struct{})
		defer close(release)
		stuck, other := &stuckStep{stuck: true, release: release}, &stuckStep{}
		svc.AddServingSteps(stuck, other)

		result := suspendWithin(t, svc)

		if len(result.ServingFailed) == 0 || len(result.ServingFailed) != len(other.stopped) {
			t.Errorf("failed %v, the other step ran for %v, want one failure and one stop per project", result.ServingFailed, other.stopped)
		}
	})
}

func TestSuspendReportsAStepThatCrashes(t *testing.T) {
	svc, _, _, _ := newSuspensionFixture()
	svc.AddServingSteps(&stuckStep{crash: true})

	result, err := svc.Suspend(context.Background(), admin, "victim", Reason{Text: "proxy abuse"})

	if err != nil {
		t.Fatalf("suspend: %v", err)
	}
	if len(result.ServingFailed) == 0 || !strings.Contains(result.ServingFailed[0].Reason, "boom") {
		t.Errorf("serving failed = %v, want the crash reported", result.ServingFailed)
	}
}
