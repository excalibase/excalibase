package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// heartbeatTimeout bounds one heartbeat round trip: a heartbeat that waits is
// a replica that looks gone.
const heartbeatTimeout = 5 * time.Second

// heartbeatKeep is how long a replica's row outlives its last beat.
const heartbeatKeep = "1 day"

// ReplicaHeartbeats records which control-plane replicas are alive. Give it a
// connection of its own (Store.ProbeDB), never the request pool: the point is
// to keep reporting while that pool is exhausted.
type ReplicaHeartbeats struct {
	db *sql.DB
}

func NewReplicaHeartbeats(db *sql.DB) *ReplicaHeartbeats {
	return &ReplicaHeartbeats{db: db}
}

// Beat marks the replica alive now by the database's clock, and drops the rows
// of replicas long gone.
func (h *ReplicaHeartbeats) Beat(ctx context.Context, replica string) error {
	ctx, cancel := context.WithTimeout(ctx, heartbeatTimeout)
	defer cancel()
	_, err := h.db.ExecContext(ctx, `
		WITH expired AS (DELETE FROM replica_heartbeats WHERE last_seen < now() - $2::interval AND replica <> $1)
		INSERT INTO replica_heartbeats (replica, last_seen) VALUES ($1, now())
		ON CONFLICT (replica) DO UPDATE SET last_seen = EXCLUDED.last_seen`, replica, heartbeatKeep)
	if err != nil {
		return fmt.Errorf("replica heartbeat: %w", err)
	}
	return nil
}

// Ages is how long ago each replica last beat, by the database's clock.
func (h *ReplicaHeartbeats) Ages(ctx context.Context) (map[string]time.Duration, error) {
	ctx, cancel := context.WithTimeout(ctx, heartbeatTimeout)
	defer cancel()
	rows, err := h.db.QueryContext(ctx, `SELECT replica, EXTRACT(EPOCH FROM now() - last_seen) FROM replica_heartbeats`)
	if err != nil {
		return nil, fmt.Errorf("read replica heartbeats: %w", err)
	}
	defer rows.Close()
	ages := map[string]time.Duration{}
	for rows.Next() {
		var replica string
		var seconds float64
		if err := rows.Scan(&replica, &seconds); err != nil {
			return nil, fmt.Errorf("read replica heartbeats: %w", err)
		}
		ages[replica] = time.Duration(seconds * float64(time.Second))
	}
	return ages, rows.Err()
}
