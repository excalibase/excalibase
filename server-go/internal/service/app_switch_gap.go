package service

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// defaultGapPoll is how often the switch of an app with a disk is sampled.
// A sample is one read of the Deployment (or of the route record on a single host), so the cost is small.
const defaultGapPoll = 200 * time.Millisecond

// gapMeter adds up the time an app served nothing while its deploy switched, from the
// samples of how many copies were ready. Its sampler goroutine is the only writer until end returns.
type gapMeter struct {
	began     time.Time
	downSince *time.Time
	total     time.Duration
	stop      chan struct{}
	done      chan struct{}
	stopOnce  sync.Once
}

// newGapMeter starts for an app that is serving now. The gap runs from the first sample that finds no
// copy ready, so the image pull and anything else done while the old copy still serves is not in it; it is
// under-counted by at most one sampling interval.
func newGapMeter(began time.Time) *gapMeter {
	return &gapMeter{began: began, stop: make(chan struct{}), done: make(chan struct{})}
}

func (m *gapMeter) observe(now time.Time, available int32) {
	switch {
	case available == 0 && m.downSince == nil:
		down := now
		m.downSince = &down
	case available > 0 && m.downSince != nil:
		m.total += now.Sub(*m.downSince)
		m.downSince = nil
	}
}

// gap counts finished stretches only: a copy still down has no finished switch.
func (m *gapMeter) gap() time.Duration { return m.total }

// end stops the sampler after one last sample and waits for it. A nil meter, or one ended twice, is fine.
func (m *gapMeter) end() {
	if m == nil {
		return
	}
	m.stopOnce.Do(func() { close(m.stop) })
	<-m.done
}

// beginGapMeter starts measuring the switch of a disk app's deploy, just before the workload is applied,
// so the stop of the old copy inside the apply (a single host does it there) is part of the gap.
// An app that serves nothing now has no gap to measure and gets no meter.
func (s *AppDeployService) beginGapMeter(ctx context.Context, deployID, namespace, name string, app *apphost.App) {
	if app.Disk == nil {
		return
	}
	available, err := s.runtime.AppReadyReplicas(ctx, namespace, name)
	if err != nil {
		log.Printf("deploy %s: read serving replicas before the switch: %v", deployID, err)
		return
	}
	if available == 0 {
		return
	}
	now := time.Now()
	meter := newGapMeter(now)
	s.gapMu.Lock()
	if s.gapMeters == nil {
		s.gapMeters = map[string]*gapMeter{}
	}
	var stale []*gapMeter
	for id, old := range s.gapMeters { // a meter whose deploy never reached its watch must not stay forever
		if now.Sub(old.began) > s.meterLifetime() {
			stale = append(stale, old)
			delete(s.gapMeters, id)
		}
	}
	if previous := s.gapMeters[deployID]; previous != nil { // a retried apply starts its meter over
		stale = append(stale, previous)
	}
	s.gapMeters[deployID] = meter
	s.gapMu.Unlock()
	for _, old := range stale {
		old.end()
	}
	go s.sampleGap(meter, namespace, name)
}

// gapMeterLifetime bounds a meter, and its sampler, whose deploy never reaches its watch.
const gapMeterLifetime = time.Hour

func (s *AppDeployService) meterLifetime() time.Duration {
	if s.gapLifetime > 0 {
		return s.gapLifetime
	}
	return gapMeterLifetime
}

// gapSampleTimeout bounds one read, so a hung API call cannot hold the watch.
const gapSampleTimeout = 5 * time.Second

// takeGapMeter hands over the deploy's meter, and forgets it.
func (s *AppDeployService) takeGapMeter(deployID string) *gapMeter {
	s.gapMu.Lock()
	defer s.gapMu.Unlock()
	meter := s.gapMeters[deployID]
	delete(s.gapMeters, deployID)
	return meter
}

// dropGapMeter ends the deploy's meter without a report: the deploy failed or was never watched.
func (s *AppDeployService) dropGapMeter(deployID string) {
	s.takeGapMeter(deployID).end()
}

// sampleGap samples the app until the meter is ended (one last sample then) or its lifetime runs out.
func (s *AppDeployService) sampleGap(meter *gapMeter, namespace, name string) {
	defer close(meter.done)
	poll := s.gapPoll
	if poll <= 0 {
		poll = defaultGapPoll
	}
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	expiry := time.NewTimer(s.meterLifetime())
	defer expiry.Stop()
	sample := func() {
		ctx, cancel := context.WithTimeout(context.Background(), gapSampleTimeout)
		defer cancel()
		if available, err := s.runtime.AppReadyReplicas(ctx, namespace, name); err == nil {
			meter.observe(time.Now(), available)
		}
	}
	for {
		select {
		case <-meter.stop:
			sample()
			return
		case <-expiry.C:
			return
		case <-ticker.C:
			sample()
		}
	}
}

// waitMeasured waits for the rollout and, for a disk app that served before, reports how long it stood still.
func (s *AppDeployService) waitMeasured(ctx context.Context, deploy *apphost.Deploy, namespace, name string, timeout time.Duration) error {
	meter := s.takeGapMeter(deploy.ID)
	err := s.runtime.WaitForAppRollout(s.notingSilentPort(ctx, deploy), namespace, name, deploy.ID, timeout)
	meter.end()
	if ctx.Err() == nil {
		s.noteImageRetry(deploy, false)
		s.noteSilentPort(deploy, 0)
	}
	if err != nil || meter == nil {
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
