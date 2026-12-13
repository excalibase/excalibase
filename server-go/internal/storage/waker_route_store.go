package storage

import (
	"context"
	"errors"
	"time"
)

// ErrNoWakerRoute is a port no sleeping database is routed on.
var ErrNoWakerRoute = errors.New("no sleeping database is routed on this port")

// WakerRoute is a sleeping serverless database's public port, routed to the
// waker on the server holding its disk (EXC-995).
type WakerRoute struct {
	ProjectID string
	Node      string
	Port      int
	Namespace string
	Cluster   string
	Service   string
	// WakerAddress and ListeningAt are set once the server's waker reported it
	// listens on the port.
	WakerAddress string
	ListeningAt  *time.Time
	State        WakerRouteState
	// DatabaseAddress is where a woken database answers.
	DatabaseAddress string
	StateAt         time.Time
}

// WakerRouteState is where a routed database is in its sleep and wake.
type WakerRouteState string

const (
	// WakerRouteSleeping: routed, the sleep is under way.
	WakerRouteSleeping WakerRouteState = "sleeping"
	// WakerRouteAsleep: asleep, the waker answers its port.
	WakerRouteAsleep WakerRouteState = "asleep"
	// WakerRouteAwake: woken; the port goes back to the database.
	WakerRouteAwake WakerRouteState = "awake"
)

// WakerRouteStore keeps the routed ports.
type WakerRouteStore interface {
	// PutWakerRoute records a route, replacing the project's earlier one; it is
	// not listened on until the waker says so again.
	PutWakerRoute(ctx context.Context, route WakerRoute) error
	// MarkWakerRouteAsleep moves a sleeping route to asleep; ErrNoWakerRoute when
	// the project has no sleeping route.
	MarkWakerRouteAsleep(ctx context.Context, projectID string) error
	// MarkWakerRouteAwake records that the database woke and answers at address;
	// ErrNoWakerRoute when the project has no asleep or awake route.
	MarkWakerRouteAwake(ctx context.Context, projectID, address string) error
	// WakerRoutes lists every route.
	WakerRoutes(ctx context.Context) ([]WakerRoute, error)
	// WakerRoutesOn lists the routes of one server.
	WakerRoutesOn(ctx context.Context, node string) ([]WakerRoute, error)
	// MarkWakerListening records that the server's waker, at address, listens on ports.
	MarkWakerListening(ctx context.Context, node, address string, ports []int) error
	// WakerRouteAt is the route on the server's port, or ErrNoWakerRoute.
	WakerRouteAt(ctx context.Context, node string, port int) (WakerRoute, error)
	// WakerRouteOf is the project's route, or ErrNoWakerRoute.
	WakerRouteOf(ctx context.Context, projectID string) (WakerRoute, error)
	// DeleteWakerRoute removes the project's route; none is not an error.
	DeleteWakerRoute(ctx context.Context, projectID string) error
}
