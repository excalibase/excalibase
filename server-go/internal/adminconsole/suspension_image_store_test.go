package adminconsole

import (
	"context"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// A healthy app: its start fails only while something of ours is away (the image store, room on the machines), which
// the cluster reports at once as a failed rollout. How long may that last before the release gives the app up?
func TestHowLongAnOutageAHealthyAppSurvives(t *testing.T) {
	for _, outage := range []time.Duration{time.Minute, 5 * time.Minute, 10 * time.Minute, 30 * time.Minute, 2 * time.Hour} {
		t.Run(outage.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				bad := &outageStart{badStart: &badStart{}, over: time.Now().Add(outage)}
				w := newWorld()
				svc, s := w.boot()
				suspendU1(svc)
				bad.server, svc.apps = s, bad
				began := time.Now()
				releaseU1(svc)
				pollFor(svc, 24*time.Hour)
				synctest.Wait()
				gaps := ""
				for _, at := range bad.tries {
					gaps += fmt.Sprintf(" %s", at.Sub(began).Round(time.Second))
				}
				t.Logf("starts at%s; a day later a1 %s, rows %d", gaps, w.apps["a1"], w.queue.noted())
				if w.apps["a1"] != apphost.StatusRunning {
					t.Errorf("a healthy app stays closed after an outage of %s", outage)
				}
			})
		})
	}
}

type outageStart struct {
	*badStart
	over time.Time
}

func (o *outageStart) ResumeApp(ctx context.Context, projectID, appID, actor string) (*apphost.App, error) {
	if appID == "a1" && o.status(appID) != apphost.StatusRunning {
		o.tries = append(o.tries, time.Now())
		if time.Now().Before(o.over) {
			time.Sleep(5 * time.Second)
			_ = o.write(func() { o.apps[appID] = apphost.StatusFailed })
			return nil, fmt.Errorf("%w: ErrImagePull", apphost.ErrStartFailed)
		}
	}
	return o.server.ResumeApp(ctx, projectID, appID, actor)
}
