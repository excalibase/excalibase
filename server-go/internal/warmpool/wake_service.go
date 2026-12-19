package warmpool

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/logsafe"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// ErrWakeWait: the database cannot wake yet (its sleep is under way, its disk
// is leased, or its server is full); the waker asks again.
var ErrWakeWait = errors.New("warmpool: the database cannot wake yet")

const postgresPort = 5432

// WakeRoutes is the route table the wake service reads and moves.
type WakeRoutes interface {
	WakerRouteAt(ctx context.Context, node string, port int) (storage.WakerRoute, error)
	WakerRouteOf(ctx context.Context, projectID string) (storage.WakerRoute, error)
	MarkWakerRouteAwake(ctx context.Context, projectID, address string) error
}

// ClusterReader reads one Cluster.
type ClusterReader interface {
	GetCRD(ctx context.Context, gvr schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, error)
}

// PodReader reads one pod.
type PodReader interface {
	GetPod(ctx context.Context, namespace, name string) (*corev1.Pod, error)
}

// PublicRouter points a database's public Service at the waker or back at the database.
type PublicRouter interface {
	RoutePublicDBServiceToWaker(ctx context.Context, namespace, service, node, address string) error
	RoutePublicDBServiceToDatabase(ctx context.Context, namespace, service, readWriteService string) error
}

// Waking is the pool's wake.
type Waking interface {
	Wake(ctx context.Context, db Database) error
}

// WakeService wakes the database asleep on a server's port when its waker
// holds a client for it (EXC-995).
type WakeService struct {
	routes   WakeRoutes
	clusters ClusterReader
	pods     PodReader
	public   PublicRouter
	pool     Waking
}

// NewWakeService returns the wake service.
func NewWakeService(routes WakeRoutes, clusters ClusterReader, pods PodReader, public PublicRouter, pool Waking) (*WakeService, error) {
	if routes == nil || clusters == nil || pods == nil || public == nil || pool == nil {
		return nil, errors.New("warmpool: the wake service needs routes, clusters, pods, the public router and the pool")
	}
	return &WakeService{routes: routes, clusters: clusters, pods: pods, public: public, pool: pool}, nil
}

// Wake wakes the database routed on node's port and returns where it answers:
// storage.ErrNoWakerRoute when none is, ErrWakeWait when it cannot wake yet.
func (s *WakeService) Wake(ctx context.Context, node string, port int) (string, error) {
	route, err := s.routes.WakerRouteAt(ctx, node, port)
	if err != nil {
		return "", err
	}
	return s.wakeRoute(ctx, route)
}

// WakeProject wakes the project's database when it sleeps and returns where it
// answers: storage.ErrNoWakerRoute when nothing sleeps for the project,
// ErrWakeWait when it cannot wake yet. It is the wake a client on the public
// port gets from the waker, for the engine that reaches the database without it.
func (s *WakeService) WakeProject(ctx context.Context, projectID string) (string, error) {
	route, err := s.routes.WakerRouteOf(ctx, projectID)
	if err != nil {
		return "", err
	}
	return s.wakeRoute(ctx, route)
}

func (s *WakeService) wakeRoute(ctx context.Context, route storage.WakerRoute) (string, error) {
	switch route.State {
	case storage.WakerRouteAwake:
		return route.DatabaseAddress, nil
	case storage.WakerRouteAsleep:
	default:
		return "", fmt.Errorf("%w: %s is going to sleep", ErrWakeWait, route.ProjectID)
	}
	db, err := s.database(ctx, route)
	if err != nil {
		return "", err
	}
	if err := s.wake(ctx, db); err != nil {
		return "", err
	}
	address, err := s.address(ctx, db)
	if err != nil {
		return "", err
	}
	err = s.routes.MarkWakerRouteAwake(ctx, route.ProjectID, address)
	if errors.Is(err, storage.ErrNoWakerRoute) {
		// The leader's pass dropped the route and gave the port back while the
		// wake ran: the database serves, so the client is answered.
		return address, nil
	}
	if err != nil {
		return "", fmt.Errorf("record the wake of %s: %w", route.ProjectID, err)
	}
	// The leader's pass gives the port back if this does not.
	if err := s.public.RoutePublicDBServiceToDatabase(ctx, route.Namespace, route.Service, readWriteService(route.Cluster)); err != nil {
		log.Printf("serverless waker: give %s's port back: %v", logsafe.Value(route.ProjectID), err)
	}
	return address, nil
}

// RecordWake marks the database's route awake after a wake that did not come
// through the waker (a user's resume, a switch to always-on), keeping the row so
// the sleep pass still gives the port back. A database with no route has nothing
// to record.
func (s *WakeService) RecordWake(ctx context.Context, db Database) error {
	address, err := s.address(ctx, db)
	if err != nil {
		return err
	}
	if err := s.routes.MarkWakerRouteAwake(ctx, db.ProjectID, address); err != nil && !errors.Is(err, storage.ErrNoWakerRoute) {
		return fmt.Errorf("record the wake of %s: %w", db.ProjectID, err)
	}
	return nil
}

func (s *WakeService) database(ctx context.Context, route storage.WakerRoute) (Database, error) {
	cluster, err := s.clusters.GetCRD(ctx, k8s.CNPGClusterGVR, route.Namespace, route.Cluster)
	if err != nil {
		return Database{}, fmt.Errorf("read %s's cluster: %w", route.ProjectID, err)
	}
	db, err := databaseOf(cluster)
	if err != nil {
		return Database{}, fmt.Errorf("read %s's cluster: %w", route.ProjectID, err)
	}
	if db.ProjectID != route.ProjectID {
		return Database{}, fmt.Errorf("the route of %s names a cluster of %s", route.ProjectID, db.ProjectID)
	}
	return db, nil
}

func (s *WakeService) wake(ctx context.Context, db Database) error {
	err := s.pool.Wake(ctx, db)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrWatchersStopped):
		log.Printf("ERROR: serverless waker: %v", err)
		return nil
	case errors.Is(err, ErrNoRoom), errors.Is(err, storage.ErrWarmDiskLeased), errors.Is(err, ErrNotPoolDatabase):
		return fmt.Errorf("%w: %w", ErrWakeWait, err)
	}
	return fmt.Errorf("wake %s: %w", db.ProjectID, err)
}

func (s *WakeService) address(ctx context.Context, db Database) (string, error) {
	pod, err := s.pods.GetPod(ctx, db.Namespace, db.Pod)
	if err != nil {
		return "", fmt.Errorf("read %s's pod: %w", db.ProjectID, err)
	}
	if pod.Status.PodIP == "" {
		return "", fmt.Errorf("%w: %s's pod has no address yet", ErrWakeWait, db.ProjectID)
	}
	return net.JoinHostPort(pod.Status.PodIP, strconv.Itoa(postgresPort)), nil
}

// readWriteService is the Service CNPG keeps on a Cluster's primary.
func readWriteService(cluster string) string { return cluster + "-rw" }
