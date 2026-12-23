package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

type fakeStateAges struct {
	ages     map[string]float64
	err      error
	deadline time.Duration
}

func (f *fakeStateAges) OldestStateAges(ctx context.Context) (map[string]float64, error) {
	if at, ok := ctx.Deadline(); ok {
		f.deadline = time.Until(at)
	}
	return f.ages, f.err
}

func TestReadProjectStates_PublishesWhatItRead(t *testing.T) {
	var published map[string]float64
	var life time.Duration
	reader := &fakeStateAges{ages: map[string]float64{"creating": 7}}
	readProjectStates(context.Background(), reader, func(ages map[string]float64, d time.Duration) {
		published, life = ages, d
	})
	if published["creating"] != 7 {
		t.Fatalf("published = %v", published)
	}
	if life <= projectStateRefresh {
		t.Fatalf("life %s must outlast one refresh %s", life, projectStateRefresh)
	}
}

// A slow platform database must not keep the read's connection.
func TestReadProjectStates_BoundsTheRead(t *testing.T) {
	reader := &fakeStateAges{}
	readProjectStates(context.Background(), reader, func(map[string]float64, time.Duration) {})
	if reader.deadline <= 0 || reader.deadline > projectStateReadTimeout {
		t.Fatalf("deadline in %s, want at most %s", reader.deadline, projectStateReadTimeout)
	}
}

// A read that failed publishes nothing, so the last one ages out instead of turning into 0.
func TestReadProjectStates_FailureIsNotZero(t *testing.T) {
	reader := &fakeStateAges{ages: map[string]float64{}, err: errors.New("database is down")}
	readProjectStates(context.Background(), reader, func(ages map[string]float64, _ time.Duration) {
		t.Fatalf("published %v after a failed read", ages)
	})
}

type fakeStateStore struct {
	storage.PlatformStore
	fakeStateAges
}

// The loop reads at once, and what it read is on the registry /metrics serves.
func TestStartProjectStateMetrics_ExportsOnTheScrape(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	startProjectStateMetrics(ctx, &fakeStateStore{fakeStateAges: fakeStateAges{ages: map[string]float64{"restoring": 321}}})

	deadline := time.Now().Add(5 * time.Second)
	for scrapedStateAge(t, "restoring") != 321 {
		if time.Now().After(deadline) {
			t.Fatal("the age never reached the registry")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// scrapedStateAge is what the default registry holds for a state now; -1 when it has no series.
func scrapedStateAge(t *testing.T, state string) float64 {
	t.Helper()
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		if family.GetName() != "excalibase_project_state_oldest_age_seconds" {
			continue
		}
		for _, sample := range family.GetMetric() {
			if sample.GetLabel()[0].GetValue() == state {
				return sample.GetGauge().GetValue()
			}
		}
	}
	return -1
}
