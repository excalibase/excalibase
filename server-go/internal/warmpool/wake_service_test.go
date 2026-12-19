package warmpool

import (
	"context"
	"errors"
	"fmt"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// memRoutes is the route table in memory.
type memRoutes struct {
	routes  map[string]storage.WakerRoute
	failPut error
}

func newMemRoutes(routes ...storage.WakerRoute) *memRoutes {
	m := &memRoutes{routes: map[string]storage.WakerRoute{}}
	for _, route := range routes {
		m.routes[route.ProjectID] = route
	}
	return m
}

func (m *memRoutes) PutWakerRoute(_ context.Context, route storage.WakerRoute) error {
	if m.failPut != nil {
		return m.failPut
	}
	route.State, route.WakerAddress, route.ListeningAt, route.DatabaseAddress = storage.WakerRouteSleeping, "", nil, ""
	m.routes[route.ProjectID] = route
	return nil
}

func (m *memRoutes) WakerRoutes(context.Context) ([]storage.WakerRoute, error) {
	routes := make([]storage.WakerRoute, 0, len(m.routes))
	for _, route := range m.routes {
		routes = append(routes, route)
	}
	return routes, nil
}

func (m *memRoutes) WakerRouteAt(_ context.Context, node string, port int) (storage.WakerRoute, error) {
	for _, route := range m.routes {
		if route.Node == node && route.Port == port {
			return route, nil
		}
	}
	return storage.WakerRoute{}, storage.ErrNoWakerRoute
}

func (m *memRoutes) WakerRouteOf(_ context.Context, projectID string) (storage.WakerRoute, error) {
	route, ok := m.routes[projectID]
	if !ok {
		return storage.WakerRoute{}, storage.ErrNoWakerRoute
	}
	return route, nil
}

func (m *memRoutes) MarkWakerRouteAsleep(_ context.Context, projectID string) error {
	return m.move(projectID, storage.WakerRouteAsleep, "", storage.WakerRouteSleeping)
}

func (m *memRoutes) MarkWakerRouteAwake(_ context.Context, projectID, address string) error {
	return m.move(projectID, storage.WakerRouteAwake, address, storage.WakerRouteAsleep, storage.WakerRouteAwake)
}

func (m *memRoutes) move(projectID string, to storage.WakerRouteState, address string, from ...storage.WakerRouteState) error {
	route, ok := m.routes[projectID]
	if !ok || !containsState(from, route.State) {
		return storage.ErrNoWakerRoute
	}
	route.State = to
	if address != "" {
		route.DatabaseAddress = address
	}
	m.routes[projectID] = route
	return nil
}

func containsState(states []storage.WakerRouteState, state storage.WakerRouteState) bool {
	for _, candidate := range states {
		if candidate == state {
			return true
		}
	}
	return false
}

func (m *memRoutes) DeleteWakerRoute(_ context.Context, projectID string) error {
	delete(m.routes, projectID)
	return nil
}

// publicRoutes records where each public Service points.
type publicRoutes struct {
	toWaker    map[string]string
	toDatabase []string
	fail       error
}

func newPublicRoutes() *publicRoutes { return &publicRoutes{toWaker: map[string]string{}} }

func (p *publicRoutes) RoutePublicDBServiceToWaker(_ context.Context, namespace, service, node, address string) error {
	if p.fail != nil {
		return p.fail
	}
	p.toWaker[namespace+"/"+service] = node + "@" + address
	return nil
}

func (p *publicRoutes) RoutePublicDBServiceToDatabase(_ context.Context, namespace, service, readWriteService string) error {
	if p.fail != nil {
		return p.fail
	}
	delete(p.toWaker, namespace+"/"+service)
	p.toDatabase = append(p.toDatabase, namespace+"/"+service+"->"+readWriteService)
	return nil
}

// clusterMap serves Clusters by namespace/name.
type clusterMap map[string]*unstructured.Unstructured

func (c clusterMap) GetCRD(_ context.Context, _ schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, error) {
	cluster, ok := c[namespace+"/"+name]
	if !ok {
		return nil, fmt.Errorf("cluster %s/%s not found", namespace, name)
	}
	return cluster, nil
}

// podIPs serves pods with an IP.
type podIPs map[string]string

func (p podIPs) GetPod(_ context.Context, namespace, name string) (*corev1.Pod, error) {
	ip, ok := p[namespace+"/"+name]
	if !ok {
		return nil, fmt.Errorf("pod %s/%s not found", namespace, name)
	}
	return &corev1.Pod{Status: corev1.PodStatus{PodIP: ip}}, nil
}

// wakeRecorder is the pool's Wake.
type wakeRecorder struct {
	woke []string
	err  error
	// during runs while the wake is under way.
	during func()
}

func (w *wakeRecorder) Wake(_ context.Context, db Database) error {
	w.woke = append(w.woke, db.ProjectID)
	if w.during != nil {
		w.during()
	}
	return w.err
}

func asleepRoute(project string, port int) storage.WakerRoute {
	return storage.WakerRoute{
		ProjectID: project, Node: "node-1", Port: port, Namespace: "ns-" + project, Cluster: project + "-postgres",
		Service: project + "-postgres-public", State: storage.WakerRouteAsleep,
	}
}

type wakeFixture struct {
	routes  *memRoutes
	public  *publicRoutes
	pool    *wakeRecorder
	service *WakeService
}

func newWakeFixture(t *testing.T, route storage.WakerRoute, cluster *unstructured.Unstructured) wakeFixture {
	t.Helper()
	f := wakeFixture{routes: newMemRoutes(route), public: newPublicRoutes(), pool: &wakeRecorder{}}
	f.public.toWaker[route.Namespace+"/"+route.Service] = "node-1@10.42.0.17"
	clusters := clusterMap{route.Namespace + "/" + route.Cluster: cluster}
	pods := podIPs{route.Namespace + "/" + route.Cluster + "-1": "10.42.1.5"}
	service, err := NewWakeService(f.routes, clusters, pods, f.public, f.pool)
	if err != nil {
		t.Fatal(err)
	}
	f.service = service
	return f
}

func TestWakeService_WakesTheDatabaseOnThePortAndGivesThePortBack(t *testing.T) {
	f := newWakeFixture(t, asleepRoute("a", 30001), sourceCluster("a", true, asleepAnnotations("a")))
	address, err := f.service.Wake(context.Background(), "node-1", 30001)
	if err != nil || address != "10.42.1.5:5432" {
		t.Fatalf("address %q, %v", address, err)
	}
	if len(f.pool.woke) != 1 || f.pool.woke[0] != "a" {
		t.Fatalf("woke %v", f.pool.woke)
	}
	if route := f.routes.routes["a"]; route.State != storage.WakerRouteAwake || route.DatabaseAddress != "10.42.1.5:5432" {
		t.Fatalf("route %+v", route)
	}
	if len(f.public.toWaker) != 0 || len(f.public.toDatabase) != 1 || f.public.toDatabase[0] != "ns-a/a-postgres-public->a-postgres-rw" {
		t.Fatalf("public routes %+v", f.public)
	}
}

// A second call for a database already woken answers where it is, and wakes nothing.
func TestWakeService_AnswersAWokenDatabaseWithoutWakingAgain(t *testing.T) {
	route := asleepRoute("a", 30001)
	route.State, route.DatabaseAddress = storage.WakerRouteAwake, "10.42.1.5:5432"
	f := newWakeFixture(t, route, sourceCluster("a", true, nil))
	address, err := f.service.Wake(context.Background(), "node-1", 30001)
	if err != nil || address != "10.42.1.5:5432" || len(f.pool.woke) != 0 {
		t.Fatalf("address %q, %v, woke %v", address, err, f.pool.woke)
	}
}

func TestWakeService_SaysWaitWhileTheSleepIsUnderWay(t *testing.T) {
	route := asleepRoute("a", 30001)
	route.State = storage.WakerRouteSleeping
	f := newWakeFixture(t, route, sourceCluster("a", true, asleepAnnotations("a")))
	if _, err := f.service.Wake(context.Background(), "node-1", 30001); !errors.Is(err, ErrWakeWait) {
		t.Fatalf("err %v", err)
	}
	if len(f.pool.woke) != 0 {
		t.Fatal("woke a database still going to sleep")
	}
}

func TestWakeService_SaysWaitWhenTheServerIsFullOrTheDiskBusy(t *testing.T) {
	for _, cause := range []error{ErrNoRoom, storage.ErrWarmDiskLeased, ErrNotPoolDatabase} {
		f := newWakeFixture(t, asleepRoute("a", 30001), sourceCluster("a", true, asleepAnnotations("a")))
		f.pool.err = fmt.Errorf("wake: %w", cause)
		if _, err := f.service.Wake(context.Background(), "node-1", 30001); !errors.Is(err, ErrWakeWait) {
			t.Fatalf("%v: err %v", cause, err)
		}
		if f.routes.routes["a"].State != storage.WakerRouteAsleep || len(f.public.toDatabase) != 0 {
			t.Fatalf("%v: the port moved for a database still asleep", cause)
		}
	}
}

func TestWakeService_AFailedWakeKeepsThePortOnTheWaker(t *testing.T) {
	f := newWakeFixture(t, asleepRoute("a", 30001), sourceCluster("a", true, asleepAnnotations("a")))
	f.pool.err = errors.New("resize refused")
	_, err := f.service.Wake(context.Background(), "node-1", 30001)
	if err == nil || errors.Is(err, ErrWakeWait) {
		t.Fatalf("err %v", err)
	}
	if f.routes.routes["a"].State != storage.WakerRouteAsleep || len(f.public.toDatabase) != 0 {
		t.Fatal("the port moved after a failed wake")
	}
}

// The database serves even when its watchers did not come back: it is woken.
func TestWakeService_AWakeWhoseWatchersStoppedStillServes(t *testing.T) {
	f := newWakeFixture(t, asleepRoute("a", 30001), sourceCluster("a", true, asleepAnnotations("a")))
	f.pool.err = fmt.Errorf("%w: a: nats down", ErrWatchersStopped)
	if address, err := f.service.Wake(context.Background(), "node-1", 30001); err != nil || address != "10.42.1.5:5432" {
		t.Fatalf("address %q, %v", address, err)
	}
}

// The port going back is the leader pass's to retry; the client is answered.
func TestWakeService_AnswersEvenWhenThePortCannotGoBackYet(t *testing.T) {
	f := newWakeFixture(t, asleepRoute("a", 30001), sourceCluster("a", true, asleepAnnotations("a")))
	f.public.fail = errors.New("api server down")
	if address, err := f.service.Wake(context.Background(), "node-1", 30001); err != nil || address != "10.42.1.5:5432" {
		t.Fatalf("address %q, %v", address, err)
	}
	if f.routes.routes["a"].State != storage.WakerRouteAwake {
		t.Fatal("the wake was not recorded")
	}
}

func TestWakeService_RefusesAPortNoDatabaseSleepsOn(t *testing.T) {
	f := newWakeFixture(t, asleepRoute("a", 30001), sourceCluster("a", true, asleepAnnotations("a")))
	for _, ask := range []struct {
		node string
		port int
	}{{"node-1", 30002}, {"node-2", 30001}} {
		if _, err := f.service.Wake(context.Background(), ask.node, ask.port); !errors.Is(err, storage.ErrNoWakerRoute) {
			t.Fatalf("%+v: err %v", ask, err)
		}
	}
	if len(f.pool.woke) != 0 {
		t.Fatal("woke something")
	}
}

// A route naming a Cluster of another project is refused, never woken.
func TestWakeService_RefusesARouteWhoseClusterIsAnotherProjects(t *testing.T) {
	f := newWakeFixture(t, asleepRoute("a", 30001), sourceCluster("a", true, asleepAnnotations("b")))
	if _, err := f.service.Wake(context.Background(), "node-1", 30001); err == nil || errors.Is(err, ErrWakeWait) {
		t.Fatalf("err %v", err)
	}
	if len(f.pool.woke) != 0 {
		t.Fatal("woke another project's database")
	}
}

// The leader's pass can drop the route while a wake runs; the client that
// started the wake is still answered, not closed.
func TestWakeService_AnswersWhenTheRouteWasDroppedDuringTheWake(t *testing.T) {
	f := newWakeFixture(t, asleepRoute("a", 30001), sourceCluster("a", true, asleepAnnotations("a")))
	f.pool.during = func() { delete(f.routes.routes, "a") }
	address, err := f.service.Wake(context.Background(), "node-1", 30001)
	if err != nil || address != "10.42.1.5:5432" {
		t.Fatalf("address %q, %v", address, err)
	}
}

// Control: a route that was never there is still refused.
func TestWakeService_StillRefusesARouteThatWasNeverThere(t *testing.T) {
	f := newWakeFixture(t, asleepRoute("a", 30001), sourceCluster("a", true, asleepAnnotations("a")))
	if _, err := f.service.Wake(context.Background(), "node-1", 30009); !errors.Is(err, storage.ErrNoWakerRoute) {
		t.Fatalf("err %v", err)
	}
}

// The engine asks by project: a sleeping database is woken without a client on its public port.
func TestWakeService_WakesAProjectsDatabaseByItsId(t *testing.T) {
	f := newWakeFixture(t, asleepRoute("a", 30001), sourceCluster("a", true, asleepAnnotations("a")))
	address, err := f.service.WakeProject(context.Background(), "a")
	if err != nil || address != "10.42.1.5:5432" {
		t.Fatalf("address %q, %v", address, err)
	}
	if len(f.pool.woke) != 1 || f.routes.routes["a"].State != storage.WakerRouteAwake {
		t.Fatalf("woke %v, route %+v", f.pool.woke, f.routes.routes["a"])
	}
	if len(f.public.toDatabase) != 1 {
		t.Fatalf("the public port did not go back: %+v", f.public)
	}
}

func TestWakeService_ByIdAnswersAWokenDatabaseWithoutWakingAgain(t *testing.T) {
	route := asleepRoute("a", 30001)
	route.State, route.DatabaseAddress = storage.WakerRouteAwake, "10.42.1.5:5432"
	f := newWakeFixture(t, route, sourceCluster("a", true, nil))
	if address, err := f.service.WakeProject(context.Background(), "a"); err != nil || address != "10.42.1.5:5432" || len(f.pool.woke) != 0 {
		t.Fatalf("address %q, %v, woke %v", address, err, f.pool.woke)
	}
}

// A project with no route is not asleep: nothing is woken, and the caller can tell.
func TestWakeService_ByIdRefusesAProjectNothingSleepsFor(t *testing.T) {
	f := newWakeFixture(t, asleepRoute("a", 30001), sourceCluster("a", true, asleepAnnotations("a")))
	if _, err := f.service.WakeProject(context.Background(), "other"); !errors.Is(err, storage.ErrNoWakerRoute) {
		t.Fatalf("err %v", err)
	}
	if len(f.pool.woke) != 0 {
		t.Fatal("woke something")
	}
}

func TestWakeService_ByIdSaysWaitWhileTheSleepIsUnderWayOrTheDiskBusy(t *testing.T) {
	route := asleepRoute("a", 30001)
	route.State = storage.WakerRouteSleeping
	f := newWakeFixture(t, route, sourceCluster("a", true, asleepAnnotations("a")))
	if _, err := f.service.WakeProject(context.Background(), "a"); !errors.Is(err, ErrWakeWait) || len(f.pool.woke) != 0 {
		t.Fatalf("err %v, woke %v", err, f.pool.woke)
	}
	busy := newWakeFixture(t, asleepRoute("a", 30001), sourceCluster("a", true, asleepAnnotations("a")))
	busy.pool.err = fmt.Errorf("wake: %w", storage.ErrWarmDiskLeased)
	if _, err := busy.service.WakeProject(context.Background(), "a"); !errors.Is(err, ErrWakeWait) {
		t.Fatalf("err %v", err)
	}
}
