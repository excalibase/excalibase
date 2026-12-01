package service

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

type fakeParity struct {
	mu       sync.Mutex
	parity   domain.ContainerParity
	err      error
	checks   int
	checkedC chan struct{}
}

func (f *fakeParity) ContainerParity(context.Context) (domain.ContainerParity, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checks++
	if f.checkedC != nil {
		select {
		case f.checkedC <- struct{}{}:
		default:
		}
	}
	return f.parity, f.err
}

func (f *fakeParity) set(parity domain.ContainerParity) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.parity = parity
}

func (f *fakeParity) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.checks
}

func openParityAlerts(alerts *AlertingService) []domain.Alert {
	var open []domain.Alert
	for _, alert := range alerts.GetActiveAlerts() {
		if alert.Metric == ContainerParityMetric {
			open = append(open, alert)
		}
	}
	return open
}

func TestParityCheckAlertsOnAnyFindingAndResolvesWhenClean(t *testing.T) {
	cases := map[string]domain.ContainerParity{
		"unresolved error row": {UnresolvedErrors: 1},
		"missing container id": {MissingContainerID: 2},
		"dangling container":   {DanglingContainerID: 1},
		"drift":                {Drift: 3},
	}
	for name, finding := range cases {
		t.Run(name, func(t *testing.T) {
			checker := &fakeParity{parity: finding}
			alerts := NewAlertingService(t.TempDir())
			job := NewContainerParityJob(checker, alerts, nil)

			job.RunOnce(context.Background())
			job.RunOnce(context.Background())
			open := openParityAlerts(alerts)
			if len(open) != 1 || open[0].ProjectID != "" || open[0].Severity != "CRITICAL" {
				t.Fatalf("want one open platform alert, got %+v", open)
			}

			checker.set(domain.ContainerParity{})
			job.RunOnce(context.Background())
			if open := openParityAlerts(alerts); len(open) != 0 {
				t.Fatalf("a clean check resolves the alert, still open: %+v", open)
			}
		})
	}
}

func TestParityCheckNamesWhatItFound(t *testing.T) {
	alerts := NewAlertingService(t.TempDir())
	checker := &fakeParity{parity: domain.ContainerParity{UnresolvedErrors: 4, Drift: 2}}
	NewContainerParityJob(checker, alerts, nil).RunOnce(context.Background())

	open := openParityAlerts(alerts)
	if len(open) != 1 {
		t.Fatalf("want one alert, got %+v", open)
	}
	for _, want := range []string{"4", "2"} {
		if !strings.Contains(open[0].Message, want) {
			t.Errorf("the alert should carry the counts, message = %q", open[0].Message)
		}
	}
}

func TestParityCheckDoesNotResolveOnAFailedRead(t *testing.T) {
	checker := &fakeParity{parity: domain.ContainerParity{Drift: 1}}
	alerts := NewAlertingService(t.TempDir())
	job := NewContainerParityJob(checker, alerts, nil)
	job.RunOnce(context.Background())

	checker.mu.Lock()
	checker.err = errors.New("database down")
	checker.parity = domain.ContainerParity{}
	checker.mu.Unlock()
	job.RunOnce(context.Background())

	if len(openParityAlerts(alerts)) != 1 {
		t.Fatal("a failed read says nothing about parity: the open alert stays")
	}
}

func TestParityCheckRunsOnlyOnTheLeader(t *testing.T) {
	checker := &fakeParity{parity: domain.ContainerParity{Drift: 1}}
	alerts := NewAlertingService(t.TempDir())
	NewContainerParityJob(checker, alerts, staticLeader(false)).RunOnce(context.Background())
	if checker.count() != 0 || len(openParityAlerts(alerts)) != 0 {
		t.Fatalf("a replica that does not lead must not check: checks=%d", checker.count())
	}
}

func TestParityCheckRunsOnScheduleAndAlerts(t *testing.T) {
	if ContainerParityEvery != 5*time.Minute {
		t.Fatalf("the plan checks every 5 minutes, got %v", ContainerParityEvery)
	}
	checker := &fakeParity{parity: domain.ContainerParity{MissingContainerID: 1}, checkedC: make(chan struct{}, 8)}
	alerts := NewAlertingService(t.TempDir())
	stop := NewContainerParityJob(checker, alerts, nil).Start(context.Background(), 10*time.Millisecond)
	defer stop()

	for i := 0; i < 3; i++ {
		select {
		case <-checker.checkedC:
		case <-time.After(5 * time.Second):
			t.Fatalf("the check stopped running on its schedule after %d runs", i)
		}
	}
	if len(openParityAlerts(alerts)) != 1 {
		t.Fatal("the scheduled run did not alert")
	}
	stop()
	settled := checker.count()
	if checker.count() != settled {
		t.Error("the check kept running after stop")
	}
}

type blockingParity struct {
	entered chan struct{}
	release chan struct{}
}

func (b blockingParity) ContainerParity(context.Context) (domain.ContainerParity, error) {
	b.entered <- struct{}{}
	<-b.release
	return domain.ContainerParity{}, nil
}

func TestParityStopWaitsForARunningCheck(t *testing.T) {
	checker := blockingParity{entered: make(chan struct{}, 1), release: make(chan struct{})}
	stop := NewContainerParityJob(checker, NewAlertingService(t.TempDir()), nil).Start(context.Background(), time.Hour)
	<-checker.entered

	stopped := make(chan struct{})
	go func() {
		stop()
		close(stopped)
	}()
	select {
	case <-stopped:
		t.Fatal("stop returned while a check was still running")
	case <-time.After(50 * time.Millisecond):
	}
	close(checker.release)
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("stop did not return after the check ended")
	}
}

type fakeSweeper struct {
	mu      sync.Mutex
	sweeps  int
	removed int
	err     error
}

func (f *fakeSweeper) SweepDeletedContainers(context.Context) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sweeps++
	return f.removed, f.err
}

func (f *fakeSweeper) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sweeps
}

func TestParityJobSweepsDeletedContainersWhenItLeads(t *testing.T) {
	checker, sweeper := &fakeParity{}, &fakeSweeper{}
	job := NewContainerParityJob(checker, NewAlertingService(t.TempDir()), nil)
	job.SetSweeper(sweeper)
	job.RunOnce(context.Background())
	if sweeper.count() != 1 || checker.count() != 1 {
		t.Fatalf("a leading run sweeps and checks once: sweeps %d, checks %d", sweeper.count(), checker.count())
	}
}

func TestParityJobDoesNotSweepWhenNotLeading(t *testing.T) {
	sweeper := &fakeSweeper{}
	job := NewContainerParityJob(&fakeParity{}, NewAlertingService(t.TempDir()), staticLeader(false))
	job.SetSweeper(sweeper)
	job.RunOnce(context.Background())
	if sweeper.count() != 0 {
		t.Fatal("only the leader sweeps")
	}
}

func TestParityJobStillChecksWhenTheSweepFails(t *testing.T) {
	checker := &fakeParity{}
	job := NewContainerParityJob(checker, NewAlertingService(t.TempDir()), nil)
	job.SetSweeper(&fakeSweeper{err: errors.New("db down")})
	job.RunOnce(context.Background())
	if checker.count() != 1 {
		t.Fatal("a failed sweep must not hide the parity check")
	}
}
