//go:build integration

package postgres

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

func wakerRoute(project, node string, port int) storage.WakerRoute {
	return storage.WakerRoute{ProjectID: project, Node: node, Port: port, Namespace: "ns-" + project, Cluster: project + "-postgres", Service: project + "-db"}
}

func TestWakerRoutes_AreKeptPerServerAndPort(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	for _, route := range []storage.WakerRoute{wakerRoute("a", "node-1", 30001), wakerRoute("b", "node-1", 30002), wakerRoute("c", "node-2", 30003)} {
		if err := store.PutWakerRoute(ctx, route); err != nil {
			t.Fatal(err)
		}
	}
	routes, err := store.WakerRoutesOn(ctx, "node-1")
	if err != nil || len(routes) != 2 {
		t.Fatalf("routes %+v, %v", routes, err)
	}
	got, err := store.WakerRouteAt(ctx, "node-1", 30002)
	if err != nil || got.ProjectID != "b" || got.Namespace != "ns-b" || got.Cluster != "b-postgres" || got.Service != "b-db" || got.ListeningAt != nil {
		t.Fatalf("route %+v, %v", got, err)
	}
	// A port is looked up on the waker's own server only.
	if _, err := store.WakerRouteAt(ctx, "node-2", 30002); !errors.Is(err, storage.ErrNoWakerRoute) {
		t.Fatalf("another server's port: %v", err)
	}
}

func TestWakerRoutes_RecordWhatTheWakerListensOn(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	_ = store.PutWakerRoute(ctx, wakerRoute("a", "node-1", 30001))
	_ = store.PutWakerRoute(ctx, wakerRoute("b", "node-1", 30002))
	_ = store.PutWakerRoute(ctx, wakerRoute("c", "node-2", 30003))
	if err := store.MarkWakerListening(ctx, "node-1", "10.0.0.7", []int{30001, 30003}); err != nil {
		t.Fatal(err)
	}
	a, _ := store.WakerRouteOf(ctx, "a")
	b, _ := store.WakerRouteOf(ctx, "b")
	c, _ := store.WakerRouteOf(ctx, "c")
	if a.ListeningAt == nil || a.WakerAddress != "10.0.0.7" {
		t.Fatalf("a: %+v", a)
	}
	if b.ListeningAt != nil || c.ListeningAt != nil {
		t.Fatalf("a port not listened on, or another server's, was marked: b %+v c %+v", b, c)
	}
	// Routing the project again starts over: the waker has to say it again.
	if err := store.PutWakerRoute(ctx, wakerRoute("a", "node-1", 30001)); err != nil {
		t.Fatal(err)
	}
	if a, _ = store.WakerRouteOf(ctx, "a"); a.ListeningAt != nil || a.WakerAddress != "" {
		t.Fatalf("a re-route kept the old answer: %+v", a)
	}
}

func TestWakerRoutes_DeleteIsIdempotent(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	_ = store.PutWakerRoute(ctx, wakerRoute("a", "node-1", 30001))
	for range 2 {
		if err := store.DeleteWakerRoute(ctx, "a"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.WakerRouteOf(ctx, "a"); !errors.Is(err, storage.ErrNoWakerRoute) {
		t.Fatalf("deleted route: %v", err)
	}
	routes, err := store.WakerRoutesOn(ctx, "node-1")
	if err != nil || len(routes) != 0 {
		t.Fatalf("routes %+v, %v", routes, err)
	}
}

// Two databases cannot be routed on one server's port.
func TestWakerRoutes_RefuseASecondDatabaseOnAPort(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	_ = store.PutWakerRoute(ctx, wakerRoute("a", "node-1", 30001))
	if err := store.PutWakerRoute(ctx, wakerRoute("b", "node-1", 30001)); err == nil {
		t.Fatal("a second database took the port")
	}
}

// A route goes sleeping, asleep, awake; each step only from the one before,
// and routing again starts over.
func TestWakerRoutes_StepThroughSleepAndWake(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	_ = store.PutWakerRoute(ctx, wakerRoute("a", "node-1", 30001))
	if route, _ := store.WakerRouteOf(ctx, "a"); route.State != storage.WakerRouteSleeping {
		t.Fatalf("a new route is %q", route.State)
	}
	if err := store.MarkWakerRouteAwake(ctx, "a", "10.42.0.9:5432"); !errors.Is(err, storage.ErrNoWakerRoute) {
		t.Fatalf("woke a database still going to sleep: %v", err)
	}
	if err := store.MarkWakerRouteAsleep(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkWakerRouteAsleep(ctx, "a"); !errors.Is(err, storage.ErrNoWakerRoute) {
		t.Fatalf("asleep twice: %v", err)
	}
	if err := store.MarkWakerRouteAwake(ctx, "a", "10.42.0.9:5432"); err != nil {
		t.Fatal(err)
	}
	route, _ := store.WakerRouteOf(ctx, "a")
	if route.State != storage.WakerRouteAwake || route.DatabaseAddress != "10.42.0.9:5432" || route.StateAt.IsZero() {
		t.Fatalf("woken route %+v", route)
	}
	_ = store.PutWakerRoute(ctx, wakerRoute("a", "node-1", 30001))
	if route, _ = store.WakerRouteOf(ctx, "a"); route.State != storage.WakerRouteSleeping || route.DatabaseAddress != "" {
		t.Fatalf("re-routed %+v", route)
	}
	if err := store.MarkWakerRouteAsleep(ctx, "missing"); !errors.Is(err, storage.ErrNoWakerRoute) {
		t.Fatalf("a missing route: %v", err)
	}
}

func TestWakerRoutes_ListsEveryServersRoutes(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	_ = store.PutWakerRoute(ctx, wakerRoute("a", "node-1", 30001))
	_ = store.PutWakerRoute(ctx, wakerRoute("b", "node-2", 30002))
	routes, err := store.WakerRoutes(ctx)
	if err != nil || len(routes) != 2 || routes[0].ProjectID != "a" || routes[1].ProjectID != "b" {
		t.Fatalf("routes %+v, %v", routes, err)
	}
}
