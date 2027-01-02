package service

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// slowToGo is a cluster where the copies go late: the deletion's own wait fails, and the next one ends after let.
type slowToGo struct {
	AppRuntime
	app   string
	waits atomic.Int32
	let   chan struct{}
}

func (c *slowToGo) WaitForAppPodsGone(ctx context.Context, ns, id string, limit time.Duration) error {
	if id == c.app {
		if c.waits.Add(1) == 1 {
			return errors.New("a copy still runs")
		}
		<-c.let
	}
	return c.AppRuntime.WaitForAppPodsGone(ctx, ns, id, limit)
}

// A deletion that could not stop an app is given up, and the app is stopped to the end and started in the background.
// The run that gave it up has ended by then, and its lease on the project with it: that is not the app's lease.
func TestAGivenUpDeletionStartsAnAppWhoseCopiesGoLate(t *testing.T) {
	l := newUndoneLabOf(t, "app-only")
	cluster := &slowToGo{AppRuntime: l.apps.svc.runtime, app: l.apps.app.ID, let: make(chan struct{})}
	l.apps.svc.runtime = cluster
	var behind sync.WaitGroup
	l.apps.svc.async = func(run func()) { behind.Go(run) }

	if _, err := l.svc.ScheduleDeletion(context.Background(), l.project, DeprovisionOptions{}); err == nil {
		t.Fatal("the deletion went through: nothing was given up")
	}
	close(cluster.let)
	behind.Wait()
	app := l.app()
	if app.Status != apphost.StatusRunning {
		t.Errorf("the deletion was given up and the app is %s, stopped by %q, failure %+v", app.Status, app.StoppedBy, app.LifecycleFailure)
	}
}
