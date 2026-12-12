package main

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"

	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// reservedConnections stay free of the platform's pools for the superuser and
// for maintenance, as Postgres's own superuser_reserved_connections does.
const reservedConnections = 10

// rolloutPods is the most pods that hold connections at once. A rolling update
// starts the next new pod as soon as it tells an old one to stop, and a stopping
// pod keeps its connections while it drains, so every replica can be there twice.
func rolloutPods(replicas int) int { return 2 * replicas }

// checkConnectionBudget refuses to start when the replicas, twice over
// during a rollout, could together open more platform-database connections than the
// database allows (EXC-914). Failing closed here is a clear message at boot;
// the alternative is a rollout that starves the pods already serving.
func checkConnectionBudget(ctx context.Context, db *sql.DB, mainPool, replicas, listeners int) error {
	var raw string
	if err := db.QueryRowContext(ctx, `SHOW max_connections`).Scan(&raw); err != nil {
		return fmt.Errorf("read max_connections: %w", err)
	}
	limit, err := strconv.Atoi(raw)
	if err != nil {
		return fmt.Errorf("max_connections %q is not a number: %w", raw, err)
	}
	return connectionBudget(limit, mainPool, replicas, listeners)
}

// connectionBudget is the arithmetic of checkConnectionBudget.
// listeners are the connections a pod holds on top of its pools, for LISTEN.
func connectionBudget(maxConnections, mainPool, replicas, listeners int) error {
	perPod := pgstore.ConnectionsPerReplica(mainPool) + listeners
	pods := rolloutPods(replicas)
	need, usable := pods*perPod, maxConnections-reservedConnections
	if need <= usable {
		return nil
	}
	return fmt.Errorf("%d pods (PROVISIONING_REPLICAS=%d, twice over during a rollout) of up to %d connections each (PLATFORM_DB_MAX_CONNS=%d) need %d, "+
		"but the database's max_connections is %d and %d are kept free: raise max_connections or lower PLATFORM_DB_MAX_CONNS",
		pods, replicas, perPod, mainPool, need, maxConnections, reservedConnections)
}
