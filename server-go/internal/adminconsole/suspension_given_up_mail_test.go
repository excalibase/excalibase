package adminconsole

import (
	"context"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// An app that never starts: a day of tries, one mail and not one for each; a server that dies between the mail and the
// count writes it once more, never none.
func TestOneMailAfterADayOfTries(t *testing.T) {
	for _, refused := range []bool{false, true} {
		for _, dies := range []bool{false, true} {
			t.Run(fmt.Sprintf("refused %v, dies %v", refused, dies), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					oneMailAfterADay(t, refused, dies)
				})
			})
		}
	}
}

func oneMailAfterADay(t *testing.T, refused, dies bool) {
	t.Helper()
	w := newWorld()
	svc, s := w.boot()
	suspendU1(svc)
	why := apphost.ErrStartFailed
	if refused {
		why = apphost.ErrStartRefused
	}
	bad := &badStart{server: s, err: why, fails: 1000, takes: 5 * time.Second}
	svc.apps = bad
	told := 0
	note := func(_ context.Context, _, _ string, r bool) {
		told++
		if r != refused {
			t.Errorf("told refused %v", r)
		}
		if dies && told == 1 {
			s.die()
		}
	}
	svc.SetNotStarted(note)
	releaseU1(svc)
	pollFor(svc, 30*time.Hour)
	if dies {
		next, s2 := w.boot()
		next.apps = &badStart{server: s2, err: why, fails: 1000, takes: 5 * time.Second}
		next.SetNotStarted(note)
		pollFor(next, 3*time.Hour)
	}
	synctest.Wait()
	want := 1
	if dies {
		want = 2
	}
	if told != want || w.queue.noted() != 0 {
		t.Errorf("%d mails, want %d; rows %d", told, want, w.queue.noted())
	}
}

// The last try fails on an account suspended again meanwhile: its owners are not told that a release gave the app up.
func TestNoMailWhenTheAccountIsSuspendedDuringTheLastTry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld()
		svc, s := w.boot()
		suspendU1(svc)
		bad := &badStart{server: s, err: apphost.ErrStartRefused, fails: 1000, takes: 5 * time.Second}
		svc.apps = suspendedAtTry{bad, svc}
		told := 0
		svc.SetNotStarted(func(context.Context, string, string, bool) { told++ })
		releaseU1(svc)
		pollFor(svc, 3*time.Hour)
		synctest.Wait()
		if len(bad.tries) < maxRefused {
			t.Fatalf("%d tries, the case does not hold", len(bad.tries))
		}
		if told != 0 {
			t.Errorf("%d mails on a suspended account", told)
		}
	})
}

// suspendedAtTry suspends the account while the last refused start is under way.
type suspendedAtTry struct {
	*badStart
	svc *SuspensionService
}

func (b suspendedAtTry) ResumeApp(ctx context.Context, projectID, appID, actor string) (*apphost.App, error) {
	app, err := b.badStart.ResumeApp(ctx, projectID, appID, actor)
	if appID == "a1" && err != nil && len(b.tries) == maxRefused {
		_ = b.server.Suspend(ctx, Suspension{UserID: "u1", Reason: "again", Code: ReasonOther, At: time.Now()}, nil)
	}
	return app, err
}
