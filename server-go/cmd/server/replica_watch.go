package main

import (
	"context"
	"log"
	"sync/atomic"
	"time"

	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

const (
	// replicaWatchInterval is how often a pod counts the pods alive.
	replicaWatchInterval = 30 * time.Second
	// replicaAliveWithin: pods beat every 30 seconds, so one silent for three beats is gone.
	replicaAliveWithin = 90 * time.Second
	// replicaAlertAfter lets a rollout's extra pod come and go without an alert.
	replicaAlertAfter = 5 * time.Minute
)

type heartbeatAges interface {
	Ages(ctx context.Context) (map[string]time.Duration, error)
}

// replicaWatch compares the pods the heartbeats show alive with
// PROVISIONING_REPLICAS (EXC-916). kubectl scale or an autoscaler can run more
// pods than configured; then every suspension check and the stopped-project
// sweep act as from two replicas up, and an error is logged once it lasts.
type replicaWatch struct {
	configured int
	ages       heartbeatAges
	now        func() time.Time
	live       atomic.Int64
	// overSince is when more pods than configured were first seen; zero when not. Read only by check.
	overSince time.Time
	alerted   bool
}

// check counts the pods alive. An unreadable count keeps the last one.
func (w *replicaWatch) check(ctx context.Context) {
	ages, err := w.ages.Ages(ctx)
	if err != nil {
		log.Printf("WARN: replica count: %v", err)
		return
	}
	live := 0
	for _, age := range ages {
		if age < replicaAliveWithin {
			live++
		}
	}
	w.live.Store(int64(live))
	orgguard.SetLiveReplicas(live)
	w.alertWhenOver(live)
}

func (w *replicaWatch) alertWhenOver(live int) {
	if live <= w.configured {
		if w.alerted {
			log.Printf("INFO: replica count: %d provisioning pods alive, within PROVISIONING_REPLICAS=%d again", live, w.configured)
		}
		w.overSince, w.alerted = time.Time{}, false
		return
	}
	if w.overSince.IsZero() {
		w.overSince = w.now()
	}
	if !w.alerted && w.now().Sub(w.overSince) >= replicaAlertAfter {
		w.alerted = true
		log.Printf("ERROR: replica count: %d provisioning pods alive but PROVISIONING_REPLICAS=%d; suspension checks and the stopped-project sweep act as for several pods, "+
			"but function and import limits still assume %d. Set PROVISIONING_REPLICAS to the real count.", live, w.configured, w.configured)
	}
}

// many reports whether this pod shares the platform database with others.
func (w *replicaWatch) many() bool { return w.configured > 1 || w.live.Load() > 1 }

// startReplicaWatch counts the pods alive every replicaWatchInterval through the
// heartbeat connection, apart from the request pool.
func startReplicaWatch(configured int, sqlStore storage.PlatformStore) *replicaWatch {
	watch := &replicaWatch{configured: configured, ages: pgstore.NewReplicaHeartbeats(heartbeatDB(sqlStore)), now: time.Now}
	go func() {
		ticker := time.NewTicker(replicaWatchInterval)
		defer ticker.Stop()
		watch.check(context.Background())
		for range ticker.C {
			watch.check(context.Background())
		}
	}()
	return watch
}
