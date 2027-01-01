package service

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1488: an add marked WithFirstDatabaseOnly (a token bound to one project) may give that project its first
// database and no other. The service itself refuses it, on both ways a database row is given its database.

// firstOnlyAdd is one of the two ways a project's database row is given its database.
type firstOnlyAdd struct {
	name string
	add  func(svc *ProvisioningService, ctx context.Context, projectID string) (*domain.ProvisioningResponse, error)
}

func firstOnlyAdds() []firstOnlyAdd {
	return []firstOnlyAdd{
		{"add", func(svc *ProvisioningService, ctx context.Context, id string) (*domain.ProvisioningResponse, error) {
			return svc.AddDatabase(ctx, id, addPostgres())
		}},
		{"add in the background", func(svc *ProvisioningService, ctx context.Context, id string) (*domain.ProvisioningResponse, error) {
			return svc.AddDatabaseInBackground(ctx, id, addPostgres())
		}},
	}
}

func firstOnly() context.Context { return WithFirstDatabaseOnly(context.Background()) }

// stubInContainer makes a database-less project row and files it in the container.
func stubInContainer(t *testing.T, svc *ProvisioningService, container string) string {
	t.Helper()
	stub := createWithoutDatabase(t, svc)
	svc.containers.(linkedContainers).Projects.Hold(stub.ProjectID, container, true)
	return stub.ProjectID
}

// containerWithADatabase is a container that already holds a built database, and a stub filed beside it.
func containerWithADatabase(t *testing.T) (*ProvisioningService, *storage.FileSystemStore, *k8s.MockClient, string, string) {
	t.Helper()
	svc, store, mock, container := containerService(t)
	stub := createWithoutDatabase(t, svc)
	addToContainer(t, svc, container)
	svc.containers.(linkedContainers).Projects.Hold(stub.ProjectID, container, true)
	return svc, store, mock, container, stub.ProjectID
}

// written is what the stores and the cluster hold, to show that a refused add wrote nothing.
type written struct {
	rows     map[string]domain.DatabaseInstance
	held     int
	services []domain.ProjectService
	calls    int
}

func writtenBy(t *testing.T, svc *ProvisioningService, store *storage.FileSystemStore, mock *k8s.MockClient, container string) written {
	t.Helper()
	all, err := store.FindAll()
	if err != nil {
		t.Fatalf("read the rows: %v", err)
	}
	rows := map[string]domain.DatabaseInstance{}
	for _, row := range all {
		rows[row.ProjectID] = *row
	}
	held, _ := svc.containers.DatabasesInProject(context.Background(), container)
	services, _ := svc.containers.ServicesOfProject(context.Background(), container)
	return written{rows: rows, held: held, services: services, calls: len(mock.Calls)}
}

func TestFirstOnlyAddGivesAnEmptyProjectItsFirstDatabase(t *testing.T) {
	for _, way := range firstOnlyAdds() {
		t.Run(way.name, func(t *testing.T) {
			svc, store, _, container := containerService(t)
			builds := backgroundAdds(svc)
			stub := stubInContainer(t, svc, container)

			resp, err := way.add(svc, firstOnly(), stub)
			if err != nil {
				t.Fatalf("first database of an empty project: %v", err)
			}
			for _, build := range *builds {
				build()
			}
			if resp.ProjectID != stub {
				t.Fatalf("answer %+v, want the stub %s", resp, stub)
			}
			if row, _ := store.FindByProjectID(stub); row.NoDatabase || row.Status != string(domain.StatusActive) {
				t.Fatalf("row %+v, want ACTIVE with its database", row)
			}
		})
	}
}

func TestFirstOnlyAddIsRefusedBesideADatabaseAndWritesNothing(t *testing.T) {
	for _, way := range firstOnlyAdds() {
		t.Run(way.name, func(t *testing.T) {
			svc, store, mock, container, stub := containerWithADatabase(t)
			builds := backgroundAdds(svc)
			before := writtenBy(t, svc, store, mock, container)

			_, err := way.add(svc, firstOnly(), stub)

			if !errors.Is(err, storage.ErrProjectHasDatabase) {
				t.Fatalf("got %v, want ErrProjectHasDatabase", err)
			}
			if len(*builds) != 0 {
				t.Fatalf("a refused add started %d builds", len(*builds))
			}
			if after := writtenBy(t, svc, store, mock, container); !reflect.DeepEqual(before, after) {
				t.Fatalf("a refused add wrote:\nbefore %+v\nafter  %+v", before, after)
			}
			if err := svc.SetMaintenanceWindow(context.Background(), stub, domain.MaintenanceWindowConfig{Window: "sunday 03:00", DurationMinutes: 60}); err != nil {
				t.Fatalf("the refused add left the project held: %v", err)
			}
		})
	}
}

// unlistableContainers is a container store that finds the project but cannot list what it holds.
type unlistableContainers struct{ storage.ProjectWriteStore }

func (unlistableContainers) ServicesOfProject(context.Context, string) ([]domain.ProjectService, error) {
	return nil, errors.New("platform database is down")
}

func TestFirstOnlyAddIsRefusedWhenTheStoreCannotBeRead(t *testing.T) {
	cases := []struct {
		name  string
		store func(storage.ProjectWriteStore) storage.ProjectWriteStore
	}{
		{"the project of the database", func(c storage.ProjectWriteStore) storage.ProjectWriteStore { return unreadableContainers{c} }},
		{"the databases of the project", func(c storage.ProjectWriteStore) storage.ProjectWriteStore { return unlistableContainers{c} }},
	}
	for _, way := range firstOnlyAdds() {
		for _, tc := range cases {
			t.Run(way.name+"/"+tc.name, func(t *testing.T) {
				svc, store, mock, container := containerService(t)
				builds := backgroundAdds(svc)
				stub := stubInContainer(t, svc, container)
				before := writtenBy(t, svc, store, mock, container)
				readable := svc.containers
				svc.SetContainerStore(tc.store(readable))

				_, err := way.add(svc, firstOnly(), stub)
				svc.SetContainerStore(readable)

				if !errors.Is(err, ErrProjectStoreUnavailable) {
					t.Fatalf("got %v, want ErrProjectStoreUnavailable", err)
				}
				if len(*builds) != 0 {
					t.Fatalf("a refused add started %d builds", len(*builds))
				}
				if after := writtenBy(t, svc, store, mock, container); !reflect.DeepEqual(before, after) {
					t.Fatalf("a refused add wrote:\nbefore %+v\nafter  %+v", before, after)
				}
			})
		}
	}
}

// projectGone is a container store in which the database's project is no longer found.
type projectGone struct{ linkedContainers }

func (projectGone) ProjectForDatabase(context.Context, string) (*domain.Project, error) {
	return nil, nil
}

func TestFirstOnlyAddWithoutAProjectAnswersAsBefore(t *testing.T) {
	for _, way := range firstOnlyAdds() {
		t.Run(way.name+"/the project is gone", func(t *testing.T) {
			svc, store, _, container := containerService(t)
			builds := backgroundAdds(svc)
			stub := stubInContainer(t, svc, container)
			svc.SetContainerStore(projectGone{svc.containers.(linkedContainers)})

			if _, err := way.add(svc, firstOnly(), stub); err != nil {
				t.Fatalf("an add whose project is gone: %v, want it let through as before", err)
			}
			for _, build := range *builds {
				build()
			}
			if row, _ := store.FindByProjectID(stub); row.NoDatabase {
				t.Fatalf("row %+v, want its database", row)
			}
		})
		t.Run(way.name+"/no such project", func(t *testing.T) {
			svc, _, _, _ := containerService(t)
			svc.SetContainerStore(projectGone{svc.containers.(linkedContainers)})
			_, plain := way.add(svc, context.Background(), "no-such-project")
			_, limited := way.add(svc, firstOnly(), "no-such-project")
			if plain == nil || limited == nil || plain.Error() != limited.Error() {
				t.Fatalf("limited %v, want the answer of an add without the limit: %v", limited, plain)
			}
		})
	}
}

// The limit is the bound caller's alone: any other caller still adds a second database beside the first.
func TestAnAddWithoutTheLimitStillAddsASecondDatabase(t *testing.T) {
	for _, way := range firstOnlyAdds() {
		t.Run(way.name, func(t *testing.T) {
			svc, store, _, container, stub := containerWithADatabase(t)
			builds := backgroundAdds(svc)

			if _, err := way.add(svc, context.Background(), stub); err != nil {
				t.Fatalf("a second database without the limit: %v", err)
			}
			for _, build := range *builds {
				build()
			}
			if row, _ := store.FindByProjectID(stub); row.NoDatabase || row.Status != string(domain.StatusActive) {
				t.Fatalf("row %+v, want ACTIVE with its database", row)
			}
			if _, held, _ := svc.databasesOf(context.Background(), container); held != 2 {
				t.Fatalf("the project holds %d databases, want 2", held)
			}
		})
	}
}

// The container route is refused at admission too, before the store's own check under its lock.
func TestFirstOnlyContainerAddIsRefusedBesideADatabase(t *testing.T) {
	ways := map[string]func(*ProvisioningService, context.Context, string) (*domain.ProvisioningResponse, error){
		"add": func(svc *ProvisioningService, ctx context.Context, c string) (*domain.ProvisioningResponse, error) {
			return svc.AddContainerDatabase(ctx, c, testUser1, namedPostgres("second"))
		},
		"add in the background": func(svc *ProvisioningService, ctx context.Context, c string) (*domain.ProvisioningResponse, error) {
			return svc.AddContainerDatabaseInBackground(ctx, c, testUser1, namedPostgres("second"))
		},
	}
	for name, add := range ways {
		t.Run(name, func(t *testing.T) {
			svc, store, mock, container := containerService(t)
			addToContainer(t, svc, container)
			builds := backgroundAdds(svc)
			before := writtenBy(t, svc, store, mock, container)

			_, err := add(svc, firstOnly(), container)

			if !errors.Is(err, storage.ErrProjectHasDatabase) {
				t.Fatalf("got %v, want ErrProjectHasDatabase", err)
			}
			if len(*builds) != 0 {
				t.Fatalf("a refused add started %d builds", len(*builds))
			}
			if after := writtenBy(t, svc, store, mock, container); !reflect.DeepEqual(before, after) {
				t.Fatalf("a refused add wrote:\nbefore %+v\nafter  %+v", before, after)
			}
		})
	}
}
