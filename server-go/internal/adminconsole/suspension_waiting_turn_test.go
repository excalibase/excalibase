package adminconsole

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// slowQueue: eight released accounts whose start hangs; the ninth waits for its turn, is then suspended by a
// server that dies.
type slowQueue struct {
	*fakeSuspensions
	mu        sync.Mutex
	suspended bool
	closedAt  time.Time
	asked     int
	hold      chan struct{}
}

func (c *slowQueue) isIt(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return id == "x" && c.suspended
}
func (c *slowQueue) Unsettled(context.Context, time.Duration) ([]UnsettledAccount, error) {
	c.asked++
	if c.asked == 1 { // the eight have their places before x is released
		return releasedAccounts("r1", "r2", "r3", "r4", "r5", "r6", "r7", "r8"), nil
	}
	return append(releasedAccounts("r1", "r2", "r3", "r4", "r5", "r6", "r7", "r8"), UnsettledAccount{UserID: "x", Suspended: c.isIt("x")}), nil
}
func (c *slowQueue) FindUser(_ context.Context, id string) (*UserRef, error) {
	return &UserRef{ID: id, Suspended: c.isIt(id)}, nil
}
func (c *slowQueue) SuspendedApps(_ context.Context, id string) ([]SuspendedApp, error) {
	if id == "x" {
		return nil, nil
	}
	return []SuspendedApp{{ProjectID: "p", AppID: id + "1"}, {ProjectID: "p", AppID: id + "2"}, {ProjectID: "p", AppID: id + "3"}}, nil
}
func (c *slowQueue) OwnedApps(_ context.Context, id string) ([]OwnedApp, error) {
	return []OwnedApp{{ProjectID: "p", AppID: id, Status: apphost.StatusRunning}}, nil
}
func (c *slowQueue) StopApp(context.Context, string, string) (*apphost.App, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closedAt.IsZero() {
		c.closedAt = time.Now()
	}
	return &apphost.App{}, nil
}
func (c *slowQueue) ResumeApp(context.Context, string, string, string) (*apphost.App, error) {
	<-c.hold
	return &apphost.App{}, nil
}

func TestAnAccountSuspendedWhileItWaitsAmongTheReleasedIsClosedAtTheNextPass(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &slowQueue{fakeSuspensions: newFakeSuspensions(), hold: make(chan struct{})}
		svc := NewSuspensionService(c, c, &captureAudit{})
		svc.UseQueue(newListedQueue(c), "one")
		svc.FinishUnsettled(context.Background())
		synctest.Wait()
		svc.FinishUnsettled(context.Background())
		synctest.Wait()
		c.mu.Lock()
		c.suspended = true
		c.mu.Unlock()
		began := time.Now()
		for range 24 {
			time.Sleep(5 * time.Minute)
			svc.FinishUnsettled(context.Background())
			synctest.Wait()
		}
		if c.closedAt.IsZero() {
			t.Error("still open two hours after the suspension")
		} else if waited := c.closedAt.Sub(began); waited > 6*time.Minute {
			t.Errorf("closed %s after the suspension, want the next pass", waited)
		}
		close(c.hold)
		synctest.Wait()
	})
}

// An honest start of 13 minutes is no failure; the pass does not start the app twice meanwhile.
type honest struct {
	*server
	takes  time.Duration
	mu     sync.Mutex
	starts map[string]int
}

func (h *honest) ResumeApp(ctx context.Context, p, id, actor string) (*apphost.App, error) {
	h.mu.Lock()
	h.starts[id]++
	h.mu.Unlock()
	if h.server.status(id) == apphost.StatusRunning { // the real one answers at once
		return &apphost.App{}, nil
	}
	time.Sleep(h.takes)
	return h.server.ResumeApp(ctx, p, id, actor)
}

func TestASlowHonestStart(t *testing.T) {
	for _, takes := range []time.Duration{9 * time.Minute, 13 * time.Minute, 20 * time.Minute} {
		t.Run(takes.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newWorld()
				svc, s := w.boot()
				suspendU1(svc)
				h := &honest{server: s, takes: takes, starts: map[string]int{}}
				svc.apps = h
				result, err := svc.Unsuspend(context.Background(), finishActor, "u1", "ok")
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("answer: restored %d failed %+v", len(result.AppsRestored), result.AppsFailed)
				for range 24 {
					svc.FinishUnsettled(context.Background())
					time.Sleep(5 * time.Minute)
				}
				time.Sleep(time.Hour)
				synctest.Wait()
				h.mu.Lock()
				defer h.mu.Unlock()
				s.wmu.Lock()
				left := s.queue.noted()
				s.wmu.Unlock()
				t.Logf("starts %v, a1 %s, notes left %d", h.starts, s.status("a1"), left)
				if s.status("a1") != apphost.StatusRunning || left != 0 {
					t.Errorf("a1 = %s, notes left %d", s.status("a1"), left)
				}
			})
		})
	}
}
