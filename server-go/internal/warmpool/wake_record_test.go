package warmpool

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A wake that skipped the waker leaves the route asleep while the database
// serves, and the credit meter would bill it as asleep.
func TestRecordWakeMarksTheRouteAwakeAndKeepsTheRow(t *testing.T) {
	f := newWakeFixture(t, asleepRoute("a", 30001), sourceCluster("a", true, asleepAnnotations("a")))
	db := awakeDB("a").DB
	db.Pod = "a-postgres-1"
	if err := f.service.RecordWake(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	route, kept := f.routes.routes["a"]
	if !kept || route.State != storage.WakerRouteAwake || route.DatabaseAddress != "10.42.1.5:5432" {
		t.Fatalf("route %+v, kept %v", route, kept)
	}
}

func TestRecordWakeOfADatabaseWithNoRouteIsNothing(t *testing.T) {
	f := newWakeFixture(t, asleepRoute("a", 30001), sourceCluster("a", true, nil))
	delete(f.routes.routes, "a")
	db := awakeDB("a").DB
	db.Pod = "a-postgres-1"
	if err := f.service.RecordWake(context.Background(), db); err != nil {
		t.Fatalf("a database that never slept: %v", err)
	}
	if _, made := f.routes.routes["a"]; made {
		t.Fatal("a route was made for a database that never slept")
	}
}

func TestAResumeRecordsTheWakeAfterThePoolWoke(t *testing.T) {
	waker := &recordingWaker{}
	gate := newTestHibernationWaking(t, &takeLeases{token: 4}, newRVClusters(0), waker)
	var recorded []Database
	gate.OnWoken(func(_ context.Context, db Database) error {
		recorded = append(recorded, db)
		return errors.New("store down")
	})
	if err := gate.Wake(context.Background(), asleepCluster()); err != nil {
		t.Fatalf("a failed record must not fail the resume: %v", err)
	}
	if len(waker.woken) != 1 || len(recorded) != 1 || recorded[0].ProjectID != "abc" {
		t.Fatalf("woken %+v, recorded %+v", waker.woken, recorded)
	}
}

func TestAFailedWakeRecordsNothing(t *testing.T) {
	gate := newTestHibernationWaking(t, &takeLeases{token: 4}, newRVClusters(0), failingWaker{})
	called := false
	gate.OnWoken(func(context.Context, Database) error { called = true; return nil })
	if err := gate.Wake(context.Background(), asleepCluster()); err == nil || called {
		t.Fatalf("err %v, recorded %v", err, called)
	}
}

type failingWaker struct{}

func (failingWaker) WakeOnResume(context.Context, Database) error { return errors.New("no room") }
