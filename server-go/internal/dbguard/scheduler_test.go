package dbguard

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/attackview"
)

type fakeLeader struct {
	leading bool
	err     error
	asked   int
}

func (f *fakeLeader) IsLeader(context.Context) (bool, error) {
	f.asked++
	return f.leading, f.err
}

func TestRunIfLeader_OnlyTheLeaderReads(t *testing.T) {
	r := newRig(t, reportOf(database(projectA, logins(attacker, 99))))
	for name, leader := range map[string]*fakeLeader{
		"follower":      {leading: false},
		"lease unknown": {leading: true, err: errors.New("db down")},
	} {
		RunIfLeader(context.Background(), r.detector, leader)
		if r.reporter.calls != 0 || len(r.banner.added) != 0 {
			t.Fatalf("%s: read %d times, added %v", name, r.reporter.calls, r.banner.added)
		}
	}
	RunIfLeader(context.Background(), r.detector, &fakeLeader{leading: true})
	if r.reporter.calls != 1 || len(r.banner.added) != 1 {
		t.Fatalf("the leader: read %d times, added %v", r.reporter.calls, r.banner.added)
	}
}

func TestRunIfLeader_AFailedReadIsLoggedAndSurvived(t *testing.T) {
	r := newRig(t, nil)
	r.reporter.err = attackview.ErrSourceFailed
	RunIfLeader(context.Background(), r.detector, &fakeLeader{leading: true})
	if len(r.banner.added) != 0 {
		t.Fatal("banned after a failed read")
	}
}

type signalReporter struct {
	fakeReporter
	called chan struct{}
}

func (s *signalReporter) Report(ctx context.Context, window attackview.Window) (*attackview.Report, error) {
	s.called <- struct{}{}
	return s.fakeReporter.Report(ctx, window)
}

func TestStart_TicksAtOnceAndEveryIntervalUntilStopped(t *testing.T) {
	r := newRig(t, reportOf())
	reporter := &signalReporter{fakeReporter: *r.reporter, called: make(chan struct{}, 100)}
	r.detector.reporter = reporter
	stop := Start(context.Background(), r.detector, &fakeLeader{leading: true}, 5*time.Millisecond)
	for i := 0; i < 3; i++ {
		select {
		case <-reporter.called:
		case <-time.After(5 * time.Second):
			t.Fatalf("tick %d never came", i)
		}
	}
	stop()
	time.Sleep(30 * time.Millisecond)
	for len(reporter.called) > 0 {
		<-reporter.called
	}
	time.Sleep(30 * time.Millisecond)
	if len(reporter.called) != 0 {
		t.Fatal("it kept ticking after stop")
	}
}
