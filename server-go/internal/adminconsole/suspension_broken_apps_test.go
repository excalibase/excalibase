package adminconsole

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// neverStarting: every account has apps whose rollout fails after 10 minutes, except "honest", which has none.
type neverStarting struct {
	*fakeSuspensions
	q      *memQueue
	mu     sync.Mutex
	held   time.Duration
	tries  int
	opened time.Time
}

func (b *neverStarting) FindUser(_ context.Context, id string) (*UserRef, error) {
	if id == "honest" {
		b.mu.Lock()
		if b.opened.IsZero() {
			b.opened = time.Now()
		}
		b.mu.Unlock()
	}
	return &UserRef{ID: id}, nil
}
func (b *neverStarting) SuspendedApps(_ context.Context, id string) ([]SuspendedApp, error) {
	if id == "honest" {
		return nil, nil
	}
	return []SuspendedApp{{ProjectID: "p", AppID: id + "1"}, {ProjectID: "p", AppID: id + "2"}, {ProjectID: "p", AppID: id + "3"}}, nil
}
func (b *neverStarting) FinishWork(_ context.Context, kind, id, owner string) (bool, time.Time, error) {
	done, again := b.q.finish(kind, id, owner)
	return done, again, nil
}
func (b *neverStarting) ResumeApp(_ context.Context, _, id, _ string) (*apphost.App, error) {
	time.Sleep(10 * time.Minute)
	b.mu.Lock()
	defer b.mu.Unlock()
	if id == "b01" {
		b.held += 10 * time.Minute
		b.tries++
	}
	return nil, errServerDied
}
func (b *neverStarting) StopApp(context.Context, string, string) (*apphost.App, error) {
	return &apphost.App{}, nil
}

func TestHowLongBrokenAppsHoldThePlacesAndTheirOwnApp(t *testing.T) {
	for _, accounts := range []int{1, 8} {
		synctest.Test(t, func(t *testing.T) {
			b := &neverStarting{fakeSuspensions: newFakeSuspensions(), q: newMemQueue()}
			svc := NewSuspensionService(b, b, &captureAudit{})
			svc.UseQueue(b.q.as(func() error { return nil }), "one")
			for i := range accounts {
				b.q.note(storage.DueAccountOpen, "b"+string(rune('0'+i)), 0)
			}
			began := time.Now()
			var noted time.Time
			for time.Since(began) < 24*time.Hour {
				svc.FinishUnsettled(context.Background())
				time.Sleep(2 * time.Second)
				if noted.IsZero() && time.Since(began) > 12*time.Hour {
					noted = time.Now()
					b.q.note(storage.DueAccountOpen, "honest", 0)
				}
			}
			b.mu.Lock()
			t.Logf("%d accounts of 3 broken apps, %d places, 24 h: one app tried %d times, locked for its owner %s; an honest release waits %s", accounts, openAtOnce, b.tries, b.held, b.opened.Sub(noted))
			b.mu.Unlock()
			time.Sleep(2 * time.Hour)
			synctest.Wait()
		})
	}
}
