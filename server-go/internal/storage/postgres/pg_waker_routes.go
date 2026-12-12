package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

var _ storage.WakerRouteStore = (*Store)(nil)

const putWakerRouteSQL = `INSERT INTO serverless_waker_routes (project_id, node, port, namespace, cluster, service)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (project_id) DO UPDATE SET node = EXCLUDED.node, port = EXCLUDED.port, namespace = EXCLUDED.namespace,
    cluster = EXCLUDED.cluster, service = EXCLUDED.service, waker_address = NULL, listening_at = NULL, created_at = NOW(),
    state = 'sleeping', database_address = NULL, state_at = NOW()`

const wakerRoutesOnSQL = `SELECT project_id, node, port, namespace, cluster, service, waker_address, listening_at, state, database_address, state_at
FROM serverless_waker_routes WHERE node = $1 ORDER BY port`

const wakerRoutesSQL = `SELECT project_id, node, port, namespace, cluster, service, waker_address, listening_at, state, database_address, state_at
FROM serverless_waker_routes ORDER BY project_id`

const wakerRouteAtSQL = `SELECT project_id, node, port, namespace, cluster, service, waker_address, listening_at, state, database_address, state_at
FROM serverless_waker_routes WHERE node = $1 AND port = $2`

const wakerRouteOfSQL = `SELECT project_id, node, port, namespace, cluster, service, waker_address, listening_at, state, database_address, state_at
FROM serverless_waker_routes WHERE project_id = $1`

const markWakerListeningSQL = `UPDATE serverless_waker_routes SET waker_address = $2, listening_at = NOW()
WHERE node = $1 AND port = ANY($3)`

const markWakerRouteAsleepSQL = `UPDATE serverless_waker_routes SET state = 'asleep', state_at = NOW()
WHERE project_id = $1 AND state = 'sleeping'`

const markWakerRouteAwakeSQL = `UPDATE serverless_waker_routes SET state = 'awake', database_address = $2, state_at = NOW()
WHERE project_id = $1 AND state IN ('asleep', 'awake')`

const deleteWakerRouteSQL = `DELETE FROM serverless_waker_routes WHERE project_id = $1`

// PutWakerRoute records a sleeping database's routed port (EXC-995).
func (s *Store) PutWakerRoute(ctx context.Context, r storage.WakerRoute) error {
	if r.ProjectID == "" || r.Node == "" || r.Namespace == "" || r.Cluster == "" || r.Service == "" || r.Port < 1 || r.Port > 65535 {
		return fmt.Errorf("put waker route: incomplete route %+v", r)
	}
	if _, err := s.db.ExecContext(ctx, putWakerRouteSQL, r.ProjectID, r.Node, r.Port, r.Namespace, r.Cluster, r.Service); err != nil {
		return fmt.Errorf("put waker route: %w", err)
	}
	return nil
}

// MarkWakerRouteAsleep records that the sleep finished.
func (s *Store) MarkWakerRouteAsleep(ctx context.Context, projectID string) error {
	return s.markWakerRoute(ctx, markWakerRouteAsleepSQL, projectID)
}

// MarkWakerRouteAwake records where the woken database answers.
func (s *Store) MarkWakerRouteAwake(ctx context.Context, projectID, address string) error {
	if address == "" {
		return fmt.Errorf("mark waker route awake: no address")
	}
	return s.markWakerRoute(ctx, markWakerRouteAwakeSQL, projectID, address)
}

func (s *Store) markWakerRoute(ctx context.Context, statement string, args ...any) error {
	result, err := s.db.ExecContext(ctx, statement, args...)
	if err != nil {
		return fmt.Errorf("mark waker route: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("mark waker route: %w", err)
	}
	if changed == 0 {
		return storage.ErrNoWakerRoute
	}
	return nil
}

// WakerRoutes lists every route.
func (s *Store) WakerRoutes(ctx context.Context) ([]storage.WakerRoute, error) {
	return s.listWakerRoutes(ctx, wakerRoutesSQL)
}

// WakerRoutesOn lists one server's routes.
func (s *Store) WakerRoutesOn(ctx context.Context, node string) ([]storage.WakerRoute, error) {
	return s.listWakerRoutes(ctx, wakerRoutesOnSQL, node)
}

func (s *Store) listWakerRoutes(ctx context.Context, query string, args ...any) ([]storage.WakerRoute, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list waker routes: %w", err)
	}
	defer rows.Close()
	var routes []storage.WakerRoute
	for rows.Next() {
		route, err := scanWakerRoute(rows)
		if err != nil {
			return nil, err
		}
		routes = append(routes, route)
	}
	return routes, rows.Err()
}

// MarkWakerListening records the ports the server's waker listens on.
func (s *Store) MarkWakerListening(ctx context.Context, node, address string, ports []int) error {
	if len(ports) == 0 {
		return nil
	}
	held := make([]int64, len(ports))
	for i, port := range ports {
		held[i] = int64(port)
	}
	if _, err := s.db.ExecContext(ctx, markWakerListeningSQL, node, address, pq.Array(held)); err != nil {
		return fmt.Errorf("mark waker listening: %w", err)
	}
	return nil
}

// WakerRouteAt is the route on the server's port.
func (s *Store) WakerRouteAt(ctx context.Context, node string, port int) (storage.WakerRoute, error) {
	return scanWakerRoute(s.db.QueryRowContext(ctx, wakerRouteAtSQL, node, port))
}

// WakerRouteOf is the project's route.
func (s *Store) WakerRouteOf(ctx context.Context, projectID string) (storage.WakerRoute, error) {
	return scanWakerRoute(s.db.QueryRowContext(ctx, wakerRouteOfSQL, projectID))
}

// DeleteWakerRoute removes the project's route.
func (s *Store) DeleteWakerRoute(ctx context.Context, projectID string) error {
	if _, err := s.db.ExecContext(ctx, deleteWakerRouteSQL, projectID); err != nil {
		return fmt.Errorf("delete waker route: %w", err)
	}
	return nil
}


func scanWakerRoute(row rowScanner) (storage.WakerRoute, error) {
	var route storage.WakerRoute
	var address sql.NullString
	var listening sql.NullTime
	var databaseAddress sql.NullString
	err := row.Scan(&route.ProjectID, &route.Node, &route.Port, &route.Namespace, &route.Cluster, &route.Service, &address, &listening,
		&route.State, &databaseAddress, &route.StateAt)
	if errors.Is(err, sql.ErrNoRows) {
		return storage.WakerRoute{}, storage.ErrNoWakerRoute
	}
	if err != nil {
		return storage.WakerRoute{}, fmt.Errorf("read waker route: %w", err)
	}
	route.WakerAddress = address.String
	route.DatabaseAddress = databaseAddress.String
	if listening.Valid {
		at := listening.Time.In(time.UTC)
		route.ListeningAt = &at
	}
	return route, nil
}
