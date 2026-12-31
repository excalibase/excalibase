package adminconsole

import (
	"context"
	"fmt"
	"testing"
	"testing/synctest"
	"time"
)

// slowOpen has passed its check when a new suspension comes: it opens p1's site only after takes. dies: its server
// is gone right after that write, before it can look at the standing again.
type slowOpen struct {
	siteStep
	takes time.Duration
	dies  bool
	began chan struct{}
}

func (o slowOpen) Restore(ctx context.Context, projectID string) error {
	if projectID != "p1" {
		return o.siteStep.Restore(ctx, projectID)
	}
	select {
	case <-o.began:
		return o.siteStep.Restore(ctx, projectID)
	default:
	}
	close(o.began)
	time.Sleep(o.takes)
	err := o.s.write(func() { o.s.open[projectID] = true })
	if o.dies {
		o.s.die()
	}
	return err
}

func pollFor(svc *SuspensionService, long time.Duration) {
	for began := time.Now(); time.Since(began) < long; time.Sleep(2 * time.Second) {
		svc.FinishUnsettled(context.Background())
	}
}

// Release on one server, a new suspension on another while the opening is on its way. One day later the account
// has to be closed.
func TestALateOpeningOnASuspendedAccount(t *testing.T) {
	for _, by := range []string{"click", "lane"} {
		for _, dies := range []bool{false, true} {
			for _, takes := range []time.Duration{time.Minute, 3 * time.Minute, 6 * time.Minute} {
				t.Run(fmt.Sprintf("by %s, dies %v, takes %s", by, dies, takes), func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						lateOpening(t, by, dies, takes)
					})
				})
			}
		}
	}
}

func lateOpening(t *testing.T, by string, dies bool, takes time.Duration) {
	t.Helper()
	w := newWorld()
	one, a := w.boot()
	two, _ := w.boot()
	suspendU1(two)
	slow := slowOpen{siteStep: siteStep{a}, takes: takes, dies: dies, began: make(chan struct{})}
	if by == "click" {
		one.steps = []ServingStep{slow}
		go releaseU1(one)
	} else {
		releaseU1(two)
		one.steps = []ServingStep{slow}
		time.Sleep(FinishQuiet + time.Second)
		one.FinishUnsettled(context.Background())
	}
	<-slow.began
	suspendU1(two)
	pollFor(two, 24*time.Hour)
	synctest.Wait()
	if wrong := w.check(); len(wrong) != 0 {
		t.Errorf("a day after the suspension: %v, rows %d", wrong, w.queue.noted())
	}
}
