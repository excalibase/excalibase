package service

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// defaultGapPoll is how often the switch of an app with a disk is sampled.
const defaultGapPoll = 250 * time.Millisecond

// gapMeter adds up the time an app served nothing while its deploy switched, from the
// samples of how many copies were available. It is not safe for concurrent use.
type gapMeter struct {
	start      time.Time
	wasServing bool
	downSince  *time.Time
	total      time.Duration
	recovered  bool
}

// newGapMeter starts at the moment the new workload is applied. An app that served nothing
// before has no gap to measure.
func newGapMeter(start time.Time, wasServing bool) *gapMeter {
	return &gapMeter{start: start, wasServing: wasServing}
}

func (m *gapMeter) observe(now time.Time, available int32) {
	if !m.wasServing {
		return
	}
	switch {
	case available == 0 && m.downSince == nil:
		down := now
		if m.total == 0 && !m.recovered {
			down = m.start // the apply itself took the old copy away before the first sample
		}
		m.downSince = &down
	case available > 0 && m.downSince != nil:
		m.total += now.Sub(*m.downSince)
		m.downSince = nil
		m.recovered = true
	}
}

// gap counts finished stretches only: a copy still down has no finished switch.
func (m *gapMeter) gap() time.Duration { return m.total }

// beginGapMeter starts measuring the switch of a disk app's deploy, just before the workload is applied.
func (s *AppDeployService) beginGapMeter(ctx context.Context, deployID, namespace, name string, app *apphost.App) {
	if app.Disk == nil {
		return
	}
	available, err := s.runtime.AppAvailableReplicas(ctx, namespace, name)
	if err != nil {
		log.Printf("deploy %s: read serving replicas before the switch: %v", deployID, err)
		return
	}
	s.gapMu.Lock()
	defer s.gapMu.Unlock()
	if s.gapMeters == nil {
		s.gapMeters = map[string]*gapMeter{}
	}
	s.gapMeters[deployID] = newGapMeter(time.Now(), available > 0)
}

func (s *AppDeployService) takeGapMeter(deployID string) *gapMeter {
	s.gapMu.Lock()
	defer s.gapMu.Unlock()
	meter := s.gapMeters[deployID]
	delete(s.gapMeters, deployID)
	return meter
}

// sampleGap samples the app until stop is closed, and takes one last sample then.
func (s *AppDeployService) sampleGap(meter *gapMeter, namespace, name string, stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	poll := s.gapPoll
	if poll <= 0 {
		poll = defaultGapPoll
	}
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	sample := func() {
		available, err := s.runtime.AppAvailableReplicas(context.Background(), namespace, name)
		if err == nil {
			meter.observe(time.Now(), available)
		}
	}
	for {
		select {
		case <-stop:
			sample()
			return
		case <-ticker.C:
			sample()
		}
	}
}

// waitMeasured waits for the rollout and, for a disk app that served before, measures how long it stood still.
func (s *AppDeployService) waitMeasured(ctx context.Context, deploy *apphost.Deploy, namespace, name string, timeout time.Duration) error {
	meter := s.takeGapMeter(deploy.ID)
	if meter == nil {
		return s.runtime.WaitForAppRollout(ctx, namespace, name, deploy.ID, timeout)
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go s.sampleGap(meter, namespace, name, stop, done)
	err := s.runtime.WaitForAppRollout(ctx, namespace, name, deploy.ID, timeout)
	close(stop)
	<-done
	if err != nil {
		return err
	}
	if gap := meter.gap(); gap > 0 {
		s.recordSwitch(deploy, gap)
	}
	return nil
}

func (s *AppDeployService) recordSwitch(deploy *apphost.Deploy, gap time.Duration) {
	report := apphost.DeployReport{}
	if deploy.Spec.Report != nil {
		report = *deploy.Spec.Report
	}
	report.Switch = &apphost.SwitchReport{GapMillis: gap.Milliseconds()}
	s.saveReport(deploy, &report)
}
