package main

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/metrics"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
)

const (
	projectStateRefresh     = 30 * time.Second
	projectStateReadTimeout = 5 * time.Second
	// projectStateLife lets two reads fail before the series disappear.
	projectStateLife = 3 * projectStateRefresh
)

type projectStateReader interface {
	OldestStateAges(ctx context.Context) (map[string]float64, error)
}

// startPlatformMetrics starts the gauges that are read in the background.
func startPlatformMetrics(ctx context.Context, budget *storagebudget.Budget, store storage.PlatformStore) {
	startStorageMetrics(ctx, budget)
	startProjectStateMetrics(ctx, store)
}

// startProjectStateMetrics exports how long the oldest project has been creating, restoring or deleting
// (EXC-1177). Every replica reads the same database, so an alert takes the max. A file store has no ages.
func startProjectStateMetrics(ctx context.Context, store storage.PlatformStore) {
	reader, ok := store.(projectStateReader)
	if !ok {
		return
	}
	go func() {
		ticker := time.NewTicker(projectStateRefresh)
		defer ticker.Stop()
		for {
			readProjectStates(ctx, reader, metrics.SetProjectStateAges)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

// readProjectStates reads once. A failed read publishes nothing, so the last one ages out instead of
// turning into 0.
func readProjectStates(ctx context.Context, reader projectStateReader, publish func(map[string]float64, time.Duration)) {
	ctx, cancel := context.WithTimeout(ctx, projectStateReadTimeout)
	defer cancel()
	ages, err := reader.OldestStateAges(ctx)
	if err != nil {
		log.Printf("project state metrics: %v", err)
		return
	}
	publish(ages, projectStateLife)
}
