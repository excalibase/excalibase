package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-946: the databases of a project are told apart by name, so an add names the database. Every database
// here is made by the real add path.

func named(name string) domain.ProvisioningRequest {
	req := addPostgres()
	req.ProjectName = name
	return req
}

func addNamed(t *testing.T, svc *ProvisioningService, container, name string) *domain.ProvisioningResponse {
	t.Helper()
	resp, err := svc.AddContainerDatabase(context.Background(), container, testUser1, named(name))
	if err != nil {
		t.Fatalf("add %q: %v", name, err)
	}
	return resp
}

func TestTheFirstDatabaseKeepsTheProjectNameAndTheSecondTakesItsOwn(t *testing.T) {
	svc, store, _, container := containerService(t, features.MultiDatabase)
	first := addNamed(t, svc, container, "")
	second := addNamed(t, svc, container, "ledger")

	firstRow, _ := store.FindByProjectID(first.ProjectID)
	secondRow, _ := store.FindByProjectID(second.ProjectID)
	if firstRow.ProjectName != "shop" || secondRow.ProjectName != "ledger" {
		t.Fatalf("names %q and %q, want shop and ledger", firstRow.ProjectName, secondRow.ProjectName)
	}
}

func TestASecondDatabaseWithoutANameIsRefused(t *testing.T) {
	svc, _, _, container := containerService(t, features.MultiDatabase)
	addNamed(t, svc, container, "")

	_, err := svc.AddContainerDatabase(context.Background(), container, testUser1, addPostgres())
	if !errors.Is(err, ErrDatabaseNameRequired) {
		t.Fatalf("got %v, want ErrDatabaseNameRequired", err)
	}
	if services, _ := svc.containers.ServicesOfProject(context.Background(), container); len(services) != 1 {
		t.Fatalf("%d databases after a refused add, want 1", len(services))
	}
}

func TestANameAlreadyInTheProjectIsRefusedIncludingOneBeingDeleted(t *testing.T) {
	svc, store, _, container := containerService(t, features.MultiDatabase)
	first := addNamed(t, svc, container, "")
	second := addNamed(t, svc, container, "ledger")

	for _, taken := range []string{"shop", "Ledger"} {
		if _, err := svc.AddContainerDatabase(context.Background(), container, testUser1, named(taken)); !errors.Is(err, ErrDatabaseNameTaken) {
			t.Errorf("name %q: got %v, want ErrDatabaseNameTaken", taken, err)
		}
	}
	row, _ := store.FindByProjectID(second.ProjectID)
	row.Status = string(domain.StatusDeleting)
	if err := store.Update(row); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddContainerDatabase(context.Background(), container, testUser1, named("ledger")); !errors.Is(err, ErrDatabaseNameTaken) {
		t.Fatalf("a name of a database being deleted: got %v, want ErrDatabaseNameTaken", err)
	}
	if _, err := store.FindByProjectID(first.ProjectID); err != nil {
		t.Fatal(err)
	}
}

func TestADatabaseNameThatIsNotAPlainNameIsRefused(t *testing.T) {
	svc, _, _, container := containerService(t, features.MultiDatabase)
	addNamed(t, svc, container, "")
	for _, bad := range []string{strings.Repeat("x", 64), "led/ger", "led\nger", "<b>x</b>", " ledger "} {
		if _, err := svc.AddContainerDatabase(context.Background(), container, testUser1, named(bad)); !errors.Is(err, ErrDatabaseRequestInvalid) {
			t.Errorf("name %q: got %v, want ErrDatabaseRequestInvalid", bad, err)
		}
	}
}

func TestANameIsRefusedWhereTheProjectsFirstDatabaseIsMadeInTheStub(t *testing.T) {
	svc, store, _, container := containerService(t, features.MultiDatabase)
	stub := createWithoutDatabase(t, svc)
	stubRow, _ := store.FindByProjectID(stub.ProjectID)
	err := svc.containers.(linkedContainers).Projects.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		return w.InsertDatabase(context.Background(), stubRow, container)
	})
	if err != nil {
		t.Fatalf("link the stub: %v", err)
	}

	if _, err := svc.AddContainerDatabase(context.Background(), container, testUser1, named("ledger")); !errors.Is(err, ErrAddDatabaseRequest) {
		t.Fatalf("got %v, want ErrAddDatabaseRequest: the first database keeps the project's name", err)
	}
}

// The add route's body as the MCP tool and Studio send it.
func TestTheBodyTheToolsSendIsAnAddThatWorks(t *testing.T) {
	svc, _, _, container := containerService(t, features.MultiDatabase)
	addNamed(t, svc, container, "")
	var req domain.ProvisioningRequest
	if err := json.Unmarshal([]byte(`{"projectName":"ledger","databaseType":"POSTGRESQL","postgresVersion":"17"}`), &req); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddContainerDatabase(context.Background(), container, testUser1, req); err != nil {
		t.Fatalf("the body add_project_database sends was refused: %v", err)
	}
}
