package adminconsole

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// stuckStarts is eight released accounts whose app never finishes starting, and one account suspended half way
// five minutes later.
type stuckStarts struct {
	*fakeSuspensions
	hold   chan struct{}
	closed bool
	asked  int
}

func (c *stuckStarts) Unsettled(context.Context, time.Duration) ([]UnsettledAccount, error) {
	c.asked++
	accounts := releasedAccounts("r1", "r2", "r3", "r4", "r5", "r6", "r7", "r8")
	if c.asked > 1 {
		accounts = append(accounts, UnsettledAccount{UserID: "abuser", Suspended: true})
	}
	return accounts, nil
}
func (c *stuckStarts) FindUser(_ context.Context, id string) (*UserRef, error) {
	return &UserRef{ID: id, Suspended: id == "abuser"}, nil
}
func (c *stuckStarts) SuspendedApps(_ context.Context, id string) ([]SuspendedApp, error) {
	if id == "abuser" {
		return nil, nil
	}
	return []SuspendedApp{{ProjectID: "p-" + id, AppID: "a-" + id}}, nil
}
func (c *stuckStarts) OwnedApps(_ context.Context, id string) ([]OwnedApp, error) {
	return []OwnedApp{{ProjectID: "p-" + id, AppID: "a-" + id, Status: apphost.StatusRunning}}, nil
}
func (c *stuckStarts) StopApp(context.Context, string, string) (*apphost.App, error) {
	c.closed = true
	return &apphost.App{}, nil
}

// ResumeApp does not look at its context, like the real one.
func (c *stuckStarts) ResumeApp(context.Context, string, string, string) (*apphost.App, error) {
	<-c.hold
	return &apphost.App{}, nil
}

func TestEightStartsThatHangDoNotKeepASuspendedAccountOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &stuckStarts{fakeSuspensions: newFakeSuspensions(), hold: make(chan struct{})}
		svc := NewSuspensionService(c, c, &captureAudit{})
		svc.UseQueue(newListedQueue(c), "one")
		svc.FinishUnsettled(context.Background())
		synctest.Wait()
		time.Sleep(5 * time.Minute)
		svc.FinishUnsettled(context.Background())
		synctest.Wait()
		if !c.closed {
			t.Error("eight starts that hang hold every place: the suspended account still runs")
		}
		close(c.hold)
		synctest.Wait()
	})
}

// A start that hangs ends the release's wait for it and names the app; one that lands after its owner paused it
// is stopped again.
func TestAStartThatHangsIsNamedAndUndoneIfItsOwnerPausedMeanwhile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		svc, s := w.boot()
		suspendU1(svc)
		hold := make(chan struct{})
		svc.apps = &startHang{server: s, hold: hold}
		var result *Result
		go func() { result, _ = svc.Unsuspend(context.Background(), finishActor, "u1", "ok") }()
		time.Sleep(time.Hour)
		synctest.Wait()
		if result == nil || len(result.AppsFailed) != 1 || result.AppsFailed[0].AppID != "a1" || len(result.AppsRestored) != 1 {
			t.Fatalf("the release did not end with the hanging app named: %+v", result)
		}
		if err := s.KeepPaused(context.Background(), "p1", "a1", true); err != nil {
			t.Fatal(err)
		}
		close(hold)
		synctest.Wait()
		if got := s.status("a1"); got != apphost.StatusStopped {
			t.Errorf("a1 = %s, want it stopped as its owner asked", got)
		}
	})
}

// startHang holds the start of a1 until let go.
type startHang struct {
	*server
	hold chan struct{}
}

func (h *startHang) ResumeApp(ctx context.Context, projectID, appID, actor string) (*apphost.App, error) {
	if appID == "a1" {
		<-h.hold
	}
	return h.server.ResumeApp(ctx, projectID, appID, actor)
}

// A start that crashes is that app's failure, not the server's end.
func TestAStartThatCrashesIsNamed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		svc, s := w.boot()
		suspendU1(svc)
		svc.apps = &startCrash{s}
		result, err := svc.Unsuspend(context.Background(), finishActor, "u1", "ok")
		if err != nil || len(result.AppsFailed) != 2 {
			t.Errorf("result %+v, %v", result, err)
		}
	})
}

type startCrash struct{ *server }

func (*startCrash) ResumeApp(context.Context, string, string, string) (*apphost.App, error) {
	panic("boom")
}
