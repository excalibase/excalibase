package adminconsole

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// crowd: eight released accounts whose app never finishes starting, and one abuser suspended half way.
type crowd struct {
	*fakeSuspensions
	hold   chan struct{}
	closed atomic.Bool
	asked  atomic.Int32
}

func (c *crowd) Unsettled(context.Context, time.Duration) ([]UnsettledAccount, error) {
	asked := c.asked.Add(1)
	users := releasedAccounts("r1", "r2", "r3", "r4", "r5", "r6", "r7", "r8")
	if asked > 1 { // suspended half way five minutes later
		users = append(users, UnsettledAccount{UserID: "abuser", Suspended: true})
	}
	return users, nil
}
func (c *crowd) FindUser(_ context.Context, id string) (*UserRef, error) {
	return &UserRef{ID: id, Suspended: id == "abuser"}, nil
}
func (c *crowd) SuspendedApps(_ context.Context, id string) ([]SuspendedApp, error) {
	if id == "abuser" {
		return nil, nil
	}
	return []SuspendedApp{{ProjectID: "p-" + id, AppID: "a-" + id}}, nil
}
func (c *crowd) OwnedApps(_ context.Context, id string) ([]OwnedApp, error) {
	return []OwnedApp{{ProjectID: "p-" + id, AppID: "a-" + id, Status: apphost.StatusRunning}}, nil
}
func (c *crowd) StopApp(context.Context, string, string) (*apphost.App, error) {
	c.closed.Store(true)
	return &apphost.App{}, nil
}
func (c *crowd) ResumeApp(ctx context.Context, _, _, _ string) (*apphost.App, error) {
	<-c.hold // like the real one, does not look at its context
	return &apphost.App{}, nil
}

func TestEightHangingStartsDoNotKeepAnAbuserOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &crowd{fakeSuspensions: newFakeSuspensions(), hold: make(chan struct{})}
		svc := NewSuspensionService(c, c, &captureAudit{})
		svc.UseQueue(newListedQueue(c), "one")
		for range 24 {
			svc.FinishUnsettled(context.Background())
			time.Sleep(5 * time.Minute)
		}
		if !c.closed.Load() {
			t.Error("two hours later the suspended account still runs: eight starts that hang hold every place")
		}
		close(c.hold)
		synctest.Wait()
	})
}
