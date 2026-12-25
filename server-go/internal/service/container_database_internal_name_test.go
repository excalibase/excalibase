package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// EXC-1185: apps bind a database by the name it has inside its server, so no two of a project may share it.

func databaseNameOf(t *testing.T, svc *ProvisioningService, id string) string {
	t.Helper()
	row, err := svc.store.FindByProjectID(id)
	if err != nil || row == nil {
		t.Fatalf("read %s: %v", id, err)
	}
	return row.DatabaseName
}

func TestASecondDatabaseGetsANameOfItsOwnFromItsDisplayName(t *testing.T) {
	svc, _, mock, container := containerService(t)
	first := addNamed(t, svc, container, "")
	second := addNamed(t, svc, container, "Order Events")

	if got := databaseNameOf(t, svc, first.ProjectID); got != "app" {
		t.Fatalf("the first database is named %q, want app", got)
	}
	if got := databaseNameOf(t, svc, second.ProjectID); got != "order_events" || second.DatabaseName != got {
		t.Fatalf("the second database is named %q, answered %q, want order_events", got, second.DatabaseName)
	}
	row, _ := svc.store.FindByProjectID(second.ProjectID)
	cluster := mock.CRDs[row.Namespace+"/"+second.ProjectID+"-postgres"]
	if cluster == nil {
		t.Fatal("no cluster for the second database")
	}
	bootstrapped, _, _ := unstructured.NestedString(cluster.Object, "spec", "bootstrap", "initdb", "database")
	if bootstrapped != "order_events" {
		t.Fatalf("the cluster creates database %q, want order_events", bootstrapped)
	}
}

func TestTwoDisplayNamesThatMakeOneNameAreStillToldApart(t *testing.T) {
	svc, _, _, container := containerService(t)
	addNamed(t, svc, container, "")
	one := addNamed(t, svc, container, "order events")
	two := addNamed(t, svc, container, "order-events")

	if a, b := databaseNameOf(t, svc, one.ProjectID), databaseNameOf(t, svc, two.ProjectID); a != "order_events" || b != "order_events_2" {
		t.Fatalf("names %q and %q, want order_events and order_events_2", a, b)
	}
}

func requestNaming(display, databaseName string) domain.ProvisioningRequest {
	req := named(display)
	req.DatabaseName = databaseName
	return req
}

func TestACallersDatabaseNameAnotherDatabaseHasIsRefused(t *testing.T) {
	svc, _, _, container := containerService(t)
	addNamed(t, svc, container, "")

	_, err := svc.AddContainerDatabase(context.Background(), container, testUser1, requestNaming("ledger", "app"))
	if !errors.Is(err, ErrDatabaseNameTaken) {
		t.Fatalf("got %v, want ErrDatabaseNameTaken", err)
	}
	if services, _ := svc.containers.ServicesOfProject(context.Background(), container); len(services) != 1 {
		t.Fatalf("%d databases after a refused add, want 1", len(services))
	}
}

func TestACallersOwnFreeDatabaseNameIsKept(t *testing.T) {
	svc, _, _, container := containerService(t)
	addNamed(t, svc, container, "")
	resp, err := svc.AddContainerDatabase(context.Background(), container, testUser1, requestNaming("ledger", "books"))
	if err != nil {
		t.Fatal(err)
	}
	if got := databaseNameOf(t, svc, resp.ProjectID); got != "books" {
		t.Fatalf("named %q, want books", got)
	}
}

func TestACallersReservedDatabaseNameIsRefused(t *testing.T) {
	svc, _, _, container := containerService(t)
	for _, name := range []string{"postgres", "template1", "mysql", "admin", "pg_x", "excalibase"} {
		_, err := svc.AddContainerDatabase(context.Background(), container, testUser1, requestNaming("ledger", name))
		if !errors.Is(err, ErrDatabaseRequestInvalid) {
			t.Fatalf("%s: got %v, want the request refused", name, err)
		}
	}
}
