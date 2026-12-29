// Package projectstoretest is the contract every storage.ProjectWriteStore
// implementation must pass: the Postgres store and the in-memory fake run the
// same cases, so the fake cannot drift from the real one (EXC-764 P2).
package projectstoretest

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	orgOne    = "org-1"
	shopSpace = "ns-shop"
	someID    = "prj-aaaaaaaaaaaa"
	primaryDB = "db-primary"
	replicaDB = "db-replica"
	stubDB    = "proj-stub"
	newDB     = "db-new"
)

var containerID = regexp.MustCompile(`^prj-[a-z2-7]{12}$`)

// Run runs the contract against fresh stores made by newStore.
func Run(t *testing.T, newStore func(t *testing.T) storage.ProjectWriteStore) {
	t.Helper()
	cases := map[string]func(*testing.T, storage.ProjectWriteStore){
		"create find delete":                                      createFindDelete,
		"a database resolves to its container":                    databaseResolvesToContainer,
		"projects of an org":                                      projectsOfOrg,
		"a legacy id is taken once":                               legacyIDTakenOnce,
		"a given id is taken once":                                givenIDTakenOnce,
		"update":                                                  update,
		"a write outside a transaction is refused":                writeOutsideTransactionRefused,
		"an error rolls the whole write back":                     errorRollsBack,
		"only an empty container is deleted":                      onlyEmptyContainerIsDeleted,
		"services of an org":                                      servicesOfAnOrg,
		"services of a container":                                 servicesOfAContainer,
		"a container takes a slot":                                containerTakesASlot,
		"a teardown frees the slot":                               teardownFreesTheSlot,
		"a database in a container takes no slot":                 databaseTakesNoSlot,
		"a replica-only container takes no slot":                  replicaContainerTakesNoSlot,
		"a replica never shares a container":                      replicaNeverSharesAContainer,
		"a container says whether it holds a replica":             containerSaysIfItHoldsAReplica,
		"a second database is refused while more are not allowed": secondDatabaseRefusedWhileFlagOff,
		"a second database is admitted once more are allowed":     secondDatabaseAdmittedWhenAllowed,
		"an add reuses the stub id the container holds":           addReusesStubID,
		"an add into a container that is not there is refused":    addIntoMissingContainerRefused,
		"a filled stub is a database, never a stub again":         filledStubIsADatabase,
		"a replica-only container takes a replica without more":   replicaOnlyContainerTakesAReplica,
		"a filled stub keeps its own namespace":                   filledStubKeepsItsNamespace,
		"a replica add never fills a stub":                        replicaAddNeverFillsAStub,
		"a failed add is recorded on the container and cleared":   addFailureRecordedAndCleared,
	}
	for name, run := range cases {
		t.Run(name, func(t *testing.T) { run(t, newStore(t)) })
	}
}

func newProject(org string) *domain.Project {
	return &domain.Project{OrgID: org, OwnerID: "u-1", Name: "Shop", Namespace: shopSpace, Status: domain.ProjectActive}
}

func newDatabase(id, org string) *domain.DatabaseInstance {
	return &domain.DatabaseInstance{ProjectID: id, ProjectName: "Shop", OrgID: org, OwnerID: "u-1", Namespace: shopSpace, StorageSize: "1Gi", Status: "ACTIVE"}
}

func write(t *testing.T, store storage.ProjectWriteStore, fn func(storage.ProjectWriter) error) {
	t.Helper()
	if err := store.WithV2Writer(context.Background(), fn); err != nil {
		t.Fatal(err)
	}
}

func createFindDelete(t *testing.T, store storage.ProjectWriteStore) {
	ctx := context.Background()
	project := newProject(orgOne)
	write(t, store, func(w storage.ProjectWriter) error { return w.CreateProject(ctx, project) })
	if !containerID.MatchString(project.ID) {
		t.Fatalf("a minted id is prj- and 12 base32 characters, got %q", project.ID)
	}
	got, err := store.FindProject(ctx, project.ID)
	if err != nil || got.OrgID != orgOne || got.Name != "Shop" || got.Namespace != shopSpace || got.Status != domain.ProjectActive {
		t.Fatalf("find: %+v %v", got, err)
	}
	write(t, store, func(w storage.ProjectWriter) error { return w.DeleteProject(ctx, project.ID) })
	if _, err := store.FindProject(ctx, project.ID); !errors.Is(err, storage.ErrContainerNotFound) {
		t.Fatalf("a deleted container is not found: %v", err)
	}
	err = store.WithV2Writer(ctx, func(w storage.ProjectWriter) error { return w.DeleteProject(ctx, project.ID) })
	if !errors.Is(err, storage.ErrContainerNotFound) {
		t.Fatalf("deleting it twice says not found: %v", err)
	}
}

func databaseResolvesToContainer(t *testing.T, store storage.ProjectWriteStore) {
	ctx := context.Background()
	project := newProject(orgOne)
	write(t, store, func(w storage.ProjectWriter) error {
		if err := w.CreateProject(ctx, project); err != nil {
			return err
		}
		return w.InsertDatabase(ctx, newDatabase("db-one", orgOne), project.ID)
	})
	got, err := store.ProjectForDatabase(ctx, "db-one")
	if err != nil || got.ID != project.ID {
		t.Fatalf("database to container: %+v %v", got, err)
	}
	if count, err := store.DatabasesInProject(ctx, project.ID); err != nil || count != 1 {
		t.Fatalf("databases in project: %d %v", count, err)
	}
	if _, err := store.ProjectForDatabase(ctx, "db-unknown"); !errors.Is(err, storage.ErrContainerNotFound) {
		t.Fatalf("an unknown database has no container: %v", err)
	}
}

func projectsOfOrg(t *testing.T, store storage.ProjectWriteStore) {
	ctx := context.Background()
	write(t, store, func(w storage.ProjectWriter) error {
		for _, org := range []string{orgOne, orgOne, "org-2"} {
			if err := w.CreateProject(ctx, newProject(org)); err != nil {
				return err
			}
		}
		return nil
	})
	if got, err := store.ProjectsOfOrg(ctx, orgOne); err != nil || len(got) != 2 {
		t.Fatalf("org-1 has two containers: %d %v", len(got), err)
	}
	if got, _ := store.ProjectsOfOrg(ctx, "org-none"); len(got) != 0 {
		t.Fatalf("an org with none lists none: %d", len(got))
	}
}

func legacyIDTakenOnce(t *testing.T, store storage.ProjectWriteStore) {
	ctx := context.Background()
	first, second := newProject(orgOne), newProject(orgOne)
	first.LegacyID, second.LegacyID = "proj-old", "proj-old"
	write(t, store, func(w storage.ProjectWriter) error { return w.CreateProject(ctx, first) })
	err := store.WithV2Writer(ctx, func(w storage.ProjectWriter) error { return w.CreateProject(ctx, second) })
	if !errors.Is(err, storage.ErrContainerExists) {
		t.Fatalf("a second container with the same legacy id: %v", err)
	}
	if got, _ := store.ProjectsOfOrg(ctx, orgOne); len(got) != 1 {
		t.Fatalf("the refused write left %d containers", len(got))
	}
}

func update(t *testing.T, store storage.ProjectWriteStore) {
	ctx := context.Background()
	project := newProject(orgOne)
	write(t, store, func(w storage.ProjectWriter) error { return w.CreateProject(ctx, project) })
	project.Name, project.Status = "Renamed", domain.ProjectDeleting
	write(t, store, func(w storage.ProjectWriter) error { return w.UpdateProject(ctx, project) })
	got, err := store.FindProject(ctx, project.ID)
	if err != nil || got.Name != "Renamed" || got.Status != domain.ProjectDeleting {
		t.Fatalf("update: %+v %v", got, err)
	}
	missing := &domain.Project{ID: someID, OrgID: orgOne, Status: domain.ProjectActive}
	err = store.WithV2Writer(ctx, func(w storage.ProjectWriter) error { return w.UpdateProject(ctx, missing) })
	if !errors.Is(err, storage.ErrContainerNotFound) {
		t.Fatalf("updating a missing container: %v", err)
	}
}

func writeOutsideTransactionRefused(t *testing.T, store storage.ProjectWriteStore) {
	ctx := context.Background()
	bare := store.BareProjectWriter()
	project := newProject(orgOne)
	for name, err := range map[string]error{
		"create": bare.CreateProject(ctx, project),
		"update": bare.UpdateProject(ctx, project),
		"delete": bare.DeleteProject(ctx, someID),
		"insert": bare.InsertDatabase(ctx, newDatabase("db-x", orgOne), someID),
		"change": bare.UpdateDatabase(ctx, newDatabase("db-x", orgOne)),
	} {
		if !errors.Is(err, storage.ErrV2WriteOutsideTransaction) {
			t.Errorf("%s outside a transaction must be refused, got %v", name, err)
		}
	}
	if got, _ := store.ProjectsOfOrg(ctx, orgOne); len(got) != 0 {
		t.Fatalf("a refused write created %d containers", len(got))
	}
}

func errorRollsBack(t *testing.T, store storage.ProjectWriteStore) {
	ctx := context.Background()
	boom := errors.New("boom")
	err := store.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
		if err := w.CreateProject(ctx, newProject(orgOne)); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("the error comes back: %v", err)
	}
	if got, _ := store.ProjectsOfOrg(ctx, orgOne); len(got) != 0 {
		t.Fatalf("a failed write left %d containers", len(got))
	}
}

func givenIDTakenOnce(t *testing.T, store storage.ProjectWriteStore) {
	ctx := context.Background()
	first, second := newProject(orgOne), newProject(orgOne)
	first.ID, second.ID = someID, someID
	write(t, store, func(w storage.ProjectWriter) error { return w.CreateProject(ctx, first) })
	err := store.WithV2Writer(ctx, func(w storage.ProjectWriter) error { return w.CreateProject(ctx, second) })
	if !errors.Is(err, storage.ErrContainerExists) {
		t.Fatalf("a given id that is taken is refused, not replaced: %v", err)
	}
}

func createWithinLimit(store storage.ProjectWriteStore, org string, limit int) error {
	ctx := context.Background()
	return store.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
		return w.CreateProjectWithinLimit(ctx, newProject(org), limit)
	})
}

func containerTakesASlot(t *testing.T, store storage.ProjectWriteStore) {
	if err := createWithinLimit(store, orgOne, 1); err != nil {
		t.Fatalf("the first container fits: %v", err)
	}
	if err := createWithinLimit(store, orgOne, 1); !errors.Is(err, storage.ErrOrgProjectLimitReached) {
		t.Fatalf("an empty container holds its slot, got %v", err)
	}
	if err := createWithinLimit(store, "org-2", 1); err != nil {
		t.Fatalf("another org has its own slots: %v", err)
	}
	if err := createWithinLimit(store, orgOne, 0); err != nil {
		t.Fatalf("a limit of zero is unlimited: %v", err)
	}
	if got, _ := store.ProjectsOfOrg(context.Background(), orgOne); len(got) != 2 {
		t.Fatalf("a refused create left a container: %d held", len(got))
	}
}

func teardownFreesTheSlot(t *testing.T, store storage.ProjectWriteStore) {
	ctx := context.Background()
	project := newProject(orgOne)
	write(t, store, func(w storage.ProjectWriter) error { return w.CreateProjectWithinLimit(ctx, project, 1) })
	for _, status := range []domain.ProjectStatus{domain.ProjectPendingDeletion, domain.ProjectDeleting, domain.ProjectBackupsPendingDelete, domain.ProjectDeleted} {
		project.Status = status
		write(t, store, func(w storage.ProjectWriter) error { return w.UpdateProject(ctx, project) })
		if err := createWithinLimit(store, orgOne, 1); err != nil {
			t.Fatalf("a %s container gave its slot up: %v", status, err)
		}
		second := lastOf(t, store, project.ID)
		write(t, store, func(w storage.ProjectWriter) error { return w.DeleteProject(ctx, second) })
	}
}

// lastOf is the id of the container the test created after the first one, so
// the next round starts with one held slot again.
func lastOf(t *testing.T, store storage.ProjectWriteStore, firstID string) string {
	t.Helper()
	all, err := store.ProjectsOfOrg(context.Background(), orgOne)
	if err != nil {
		t.Fatal(err)
	}
	for _, project := range all {
		if project.ID != firstID {
			return project.ID
		}
	}
	t.Fatal("no second container to remove")
	return ""
}

func databaseTakesNoSlot(t *testing.T, store storage.ProjectWriteStore) {
	ctx := context.Background()
	project := newProject(orgOne)
	write(t, store, func(w storage.ProjectWriter) error {
		if err := w.CreateProjectWithinLimit(ctx, project, 2); err != nil {
			return err
		}
		if err := w.InsertDatabase(ctx, newDatabase("db-one", orgOne), project.ID); err != nil {
			return err
		}
		return w.InsertDatabase(ctx, newDatabase("db-two", orgOne), project.ID)
	})
	if err := createWithinLimit(store, orgOne, 2); err != nil {
		t.Fatalf("two databases of one container are one slot: %v", err)
	}
	if err := createWithinLimit(store, orgOne, 2); !errors.Is(err, storage.ErrOrgProjectLimitReached) {
		t.Fatalf("two containers fill a limit of two: %v", err)
	}
}

// The services of every container of an org, read at once, are the ones each container lists by itself, and
// never another org's.
func servicesOfAnOrg(t *testing.T, store storage.ProjectWriteStore) {
	ctx := context.Background()
	mine, empty, theirs := newProject(orgOne), newProject(orgOne), newProject("org-2")
	write(t, store, func(w storage.ProjectWriter) error {
		return errors.Join(w.CreateProject(ctx, mine), w.CreateProject(ctx, empty), w.CreateProject(ctx, theirs))
	})
	stub := newDatabase("db-none", orgOne)
	stub.NoDatabase = true
	write(t, store, func(w storage.ProjectWriter) error {
		return errors.Join(w.InsertDatabase(ctx, newDatabase("db-one", orgOne), mine.ID), w.InsertDatabase(ctx, stub, mine.ID),
			w.InsertDatabase(ctx, newDatabase("db-theirs", "org-2"), theirs.ID))
	})

	got, err := store.ServicesOfOrg(ctx, orgOne)

	if err != nil || len(got) != 1 {
		t.Fatalf("one container of org-1 holds services: %v %v", got, err)
	}
	alone, err := store.ServicesOfProject(ctx, mine.ID)
	if err != nil || !slices.Equal(got[mine.ID], alone) {
		t.Fatalf("the org read %v and the container read %v differ (%v)", got[mine.ID], alone, err)
	}
	if none, err := store.ServicesOfOrg(ctx, "org-none"); err != nil || len(none) != 0 {
		t.Fatalf("an org with nothing has no services: %v %v", none, err)
	}
}

func servicesOfAContainer(t *testing.T, store storage.ProjectWriteStore) {
	ctx := context.Background()
	project := newProject(orgOne)
	write(t, store, func(w storage.ProjectWriter) error { return w.CreateProject(ctx, project) })
	if got, err := store.ServicesOfProject(ctx, project.ID); err != nil || len(got) != 0 {
		t.Fatalf("an empty container lists nothing: %v %v", got, err)
	}
	write(t, store, func(w storage.ProjectWriter) error {
		return w.InsertDatabase(ctx, newDatabase("db-one", orgOne), project.ID)
	})
	got, err := store.ServicesOfProject(ctx, project.ID)
	if err != nil || len(got) != 1 || got[0].Kind != domain.ServiceDatabase || got[0].ID != "db-one" || got[0].NoDatabase {
		t.Fatalf("services: %v %v", got, err)
	}
	stub := newDatabase("db-none", orgOne)
	stub.NoDatabase = true
	write(t, store, func(w storage.ProjectWriter) error { return w.InsertDatabase(ctx, stub, project.ID) })
	got, err = store.ServicesOfProject(ctx, project.ID)
	marked := map[string]bool{}
	for _, service := range got {
		marked[service.ID] = service.NoDatabase
	}
	if err != nil || len(got) != 2 || !marked["db-none"] || marked["db-one"] {
		t.Fatalf("a row without a database says so: %v %v", got, err)
	}
}

func onlyEmptyContainerIsDeleted(t *testing.T, store storage.ProjectWriteStore) {
	ctx := context.Background()
	project := newProject(orgOne)
	write(t, store, func(w storage.ProjectWriter) error {
		if err := w.CreateProject(ctx, project); err != nil {
			return err
		}
		return w.InsertDatabase(ctx, newDatabase("db-one", orgOne), project.ID)
	})
	err := store.WithV2Writer(ctx, func(w storage.ProjectWriter) error { return w.DeleteEmptyProject(ctx, project.ID, storage.KeepBackups) })
	if !errors.Is(err, storage.ErrContainerNotEmpty) {
		t.Fatalf("a container with a database is refused: %v", err)
	}
	err = store.WithV2Writer(ctx, func(w storage.ProjectWriter) error { return w.DeleteEmptyProject(ctx, someID, storage.KeepBackups) })
	if !errors.Is(err, storage.ErrContainerNotFound) {
		t.Fatalf("a missing container: %v", err)
	}
	empty := newProject(orgOne)
	write(t, store, func(w storage.ProjectWriter) error { return w.CreateProject(ctx, empty) })
	write(t, store, func(w storage.ProjectWriter) error { return w.DeleteEmptyProject(ctx, empty.ID, storage.KeepBackups) })
	if _, err := store.FindProject(ctx, empty.ID); !errors.Is(err, storage.ErrContainerNotFound) {
		t.Fatalf("the empty container is gone: %v", err)
	}
}

func newReplica(id, org, source string) *domain.DatabaseInstance {
	replica := newDatabase(id, org)
	replica.Kind, replica.SourceProjectID = domain.KindReadReplica, source
	return replica
}

// A container holding only read replicas holds no project slot (EXC-956).
func replicaContainerTakesNoSlot(t *testing.T, store storage.ProjectWriteStore) {
	ctx := context.Background()
	primary, replicaHome := newProject(orgOne), newProject(orgOne)
	write(t, store, func(w storage.ProjectWriter) error {
		if err := w.CreateProjectWithinLimit(ctx, primary, 2); err != nil {
			return err
		}
		return w.InsertDatabase(ctx, newDatabase(primaryDB, orgOne), primary.ID)
	})
	write(t, store, func(w storage.ProjectWriter) error {
		if err := w.CreateProject(ctx, replicaHome); err != nil {
			return err
		}
		return w.InsertDatabase(ctx, newReplica(replicaDB, orgOne, primaryDB), replicaHome.ID)
	})
	if err := createWithinLimit(store, orgOne, 2); err != nil {
		t.Fatalf("one primary and one replica-only container with a limit of 2 leave a slot free: %v", err)
	}
	if err := createWithinLimit(store, orgOne, 2); !errors.Is(err, storage.ErrOrgProjectLimitReached) {
		t.Fatalf("two primaries fill a limit of 2, the replica does not count: %v", err)
	}
}

// A replica and a primary never share a container, in either order.
func replicaNeverSharesAContainer(t *testing.T, store storage.ProjectWriteStore) {
	ctx := context.Background()
	withPrimary, withReplica := newProject(orgOne), newProject(orgOne)
	write(t, store, func(w storage.ProjectWriter) error {
		if err := w.CreateProject(ctx, withPrimary); err != nil {
			return err
		}
		if err := w.InsertDatabase(ctx, newDatabase(primaryDB, orgOne), withPrimary.ID); err != nil {
			return err
		}
		if err := w.CreateProject(ctx, withReplica); err != nil {
			return err
		}
		return w.InsertDatabase(ctx, newReplica(replicaDB, orgOne, primaryDB), withReplica.ID)
	})
	err := store.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
		return w.InsertDatabase(ctx, newReplica("db-replica-2", orgOne, primaryDB), withPrimary.ID)
	})
	if !errors.Is(err, storage.ErrReplicaSharesContainer) {
		t.Fatalf("a replica into a primary's container: %v", err)
	}
	err = store.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
		return w.InsertDatabase(ctx, newDatabase("db-primary-2", orgOne), withReplica.ID)
	})
	if !errors.Is(err, storage.ErrReplicaSharesContainer) {
		t.Fatalf("a primary into a replica's container: %v", err)
	}
}

// A container reports a read replica among its databases, and only its own (EXC-956).
func containerSaysIfItHoldsAReplica(t *testing.T, store storage.ProjectWriteStore) {
	ctx := context.Background()
	checker, ok := store.(storage.ContainerReplicaChecker)
	if !ok {
		t.Fatal("the store cannot say whether a container holds a replica")
	}
	primary, replicaHome, empty := newProject(orgOne), newProject(orgOne), newProject(orgOne)
	write(t, store, func(w storage.ProjectWriter) error {
		for _, container := range []*domain.Project{primary, replicaHome, empty} {
			if err := w.CreateProject(ctx, container); err != nil {
				return err
			}
		}
		if err := w.InsertDatabase(ctx, newDatabase(primaryDB, orgOne), primary.ID); err != nil {
			return err
		}
		return w.InsertDatabase(ctx, newReplica(replicaDB, orgOne, primaryDB), replicaHome.ID)
	})
	for name, want := range map[string]struct {
		id   string
		held bool
	}{"primary's": {primary.ID, false}, "replica's": {replicaHome.ID, true}, "empty": {empty.ID, false}, "unknown": {"prj-zzzzzzzzzzzz", false}} {
		if held, err := checker.ContainerHoldsReplica(ctx, want.id); err != nil || held != want.held {
			t.Errorf("%s container: %v, %v, want %v", name, held, err, want.held)
		}
	}
}

func addContainerDatabase(t *testing.T, store storage.ProjectWriteStore, inst *domain.DatabaseInstance, container string, more bool) (string, error) {
	t.Helper()
	var id string
	err := store.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		var err error
		id, err = w.InsertContainerDatabase(context.Background(), inst, container, more)
		return err
	})
	return id, err
}

func containerWithOneDatabase(t *testing.T, store storage.ProjectWriteStore) *domain.Project {
	t.Helper()
	project := newProject(orgOne)
	write(t, store, func(w storage.ProjectWriter) error { return w.CreateProject(context.Background(), project) })
	if _, err := addContainerDatabase(t, store, newDatabase("db-one", orgOne), project.ID, false); err != nil {
		t.Fatalf("the first database: %v", err)
	}
	return project
}

// EXC-946 TestSecondDatabaseRefusedWhileFlagOff: with more databases not allowed the answer is the one a
// second database has always had, ErrProjectHasDatabase, and nothing is written.
func secondDatabaseRefusedWhileFlagOff(t *testing.T, store storage.ProjectWriteStore) {
	project := containerWithOneDatabase(t, store)
	if _, err := addContainerDatabase(t, store, newDatabase("db-two", orgOne), project.ID, false); !errors.Is(err, storage.ErrProjectHasDatabase) {
		t.Fatalf("a second database with more not allowed: %v", err)
	}
	if count, _ := store.DatabasesInProject(context.Background(), project.ID); count != 1 {
		t.Fatalf("a refused add wrote a row: %d databases", count)
	}
}

func secondDatabaseAdmittedWhenAllowed(t *testing.T, store storage.ProjectWriteStore) {
	project := containerWithOneDatabase(t, store)
	second := newDatabase("db-two", orgOne)
	second.Namespace = "ns-second"
	second.ProjectName = "Second"
	if id, err := addContainerDatabase(t, store, second, project.ID, true); err != nil || id != "db-two" {
		t.Fatalf("a second database with more allowed: %q %v", id, err)
	}
	if count, _ := store.DatabasesInProject(context.Background(), project.ID); count != 2 {
		t.Fatalf("the container holds %d databases, want 2", count)
	}
}

// EXC-946 TestAddDatabaseReusesStubId: a container that holds a database-less stub (a project created
// without one) gets the new database in that row, so no second row and no second id appear.
func addReusesStubID(t *testing.T, store storage.ProjectWriteStore) {
	ctx := context.Background()
	project := newProject(orgOne)
	stub := newDatabase(stubDB, orgOne)
	stub.NoDatabase = true
	write(t, store, func(w storage.ProjectWriter) error {
		if err := w.CreateProject(ctx, project); err != nil {
			return err
		}
		return w.InsertDatabase(ctx, stub, project.ID)
	})
	id, err := addContainerDatabase(t, store, newDatabase(newDB, orgOne), project.ID, false)
	if err != nil || id != stubDB {
		t.Fatalf("the add must fill the stub: %q %v", id, err)
	}
	if count, _ := store.DatabasesInProject(ctx, project.ID); count != 1 {
		t.Fatalf("the container holds %d rows, want the stub's one", count)
	}
}

func addIntoMissingContainerRefused(t *testing.T, store storage.ProjectWriteStore) {
	project := newProject(orgOne)
	write(t, store, func(w storage.ProjectWriter) error { return w.CreateProject(context.Background(), project) })
	closing := newProject(orgOne)
	write(t, store, func(w storage.ProjectWriter) error {
		if err := w.CreateProject(context.Background(), closing); err != nil {
			return err
		}
		closing.Status = domain.ProjectPendingDeletion
		return w.UpdateProject(context.Background(), closing)
	})
	for name, add := range map[string]func() (string, error){
		"closing": func() (string, error) {
			return addContainerDatabase(t, store, newDatabase("db-z", orgOne), closing.ID, true)
		},
		"unknown": func() (string, error) {
			return addContainerDatabase(t, store, newDatabase("db-x", orgOne), someID, true)
		},
		"another org's": func() (string, error) {
			return addContainerDatabase(t, store, newDatabase("db-y", "org-2"), project.ID, true)
		},
	} {
		if _, err := add(); !errors.Is(err, storage.ErrContainerNotFound) {
			t.Errorf("%s container: %v", name, err)
		}
	}
}

// EXC-946 F1: filling a stub moves it out of the stub state in the same write, so the next add sees a
// database: a second fill is refused, or is a new row when more are allowed.
func filledStubIsADatabase(t *testing.T, store storage.ProjectWriteStore) {
	ctx := context.Background()
	project := newProject(orgOne)
	stub := newDatabase(stubDB, orgOne)
	stub.NoDatabase = true
	write(t, store, func(w storage.ProjectWriter) error {
		if err := w.CreateProject(ctx, project); err != nil {
			return err
		}
		return w.InsertDatabase(ctx, stub, project.ID)
	})
	if id, err := addContainerDatabase(t, store, newDatabase("db-first", orgOne), project.ID, false); err != nil || id != stubDB {
		t.Fatalf("the first add fills the stub: %q %v", id, err)
	}
	if _, err := addContainerDatabase(t, store, newDatabase("db-again", orgOne), project.ID, false); !errors.Is(err, storage.ErrProjectHasDatabase) {
		t.Fatalf("the filled stub is a database: %v", err)
	}
	more := newDatabase("db-more", orgOne)
	more.ProjectName = "More"
	id, err := addContainerDatabase(t, store, more, project.ID, true)
	if err != nil || id != "db-more" {
		t.Fatalf("with more allowed the next add is a new row, not the stub again: %q %v", id, err)
	}
}

// A container that holds only a replica is not one that holds a database: a replica add needs no more.
func replicaOnlyContainerTakesAReplica(t *testing.T, store storage.ProjectWriteStore) {
	ctx := context.Background()
	primary, home := newProject(orgOne), newProject(orgOne)
	write(t, store, func(w storage.ProjectWriter) error {
		if err := w.CreateProject(ctx, primary); err != nil {
			return err
		}
		if err := w.InsertDatabase(ctx, newDatabase(primaryDB, orgOne), primary.ID); err != nil {
			return err
		}
		if err := w.CreateProject(ctx, home); err != nil {
			return err
		}
		return w.InsertDatabase(ctx, newReplica(replicaDB, orgOne, primaryDB), home.ID)
	})
	if id, err := addContainerDatabase(t, store, newReplica("db-replica-2", orgOne, primaryDB), home.ID, false); err != nil || id != "db-replica-2" {
		t.Fatalf("a replica-only container takes another replica without more: %q %v", id, err)
	}
}

func containerWithStub(t *testing.T, store storage.ProjectWriteStore, namespace string) *domain.Project {
	t.Helper()
	ctx := context.Background()
	project := newProject(orgOne)
	stub := newDatabase(stubDB, orgOne)
	stub.NoDatabase, stub.Namespace = true, namespace
	write(t, store, func(w storage.ProjectWriter) error {
		if err := w.CreateProject(ctx, project); err != nil {
			return err
		}
		return w.InsertDatabase(ctx, stub, project.ID)
	})
	return project
}

// EXC-946: apps and the interrupted-add recovery resolve the namespace from the stub's row, so a fill keeps it
// and tells the add to build there, whatever namespace the add was made with.
func filledStubKeepsItsNamespace(t *testing.T, store storage.ProjectWriteStore) {
	project := containerWithStub(t, store, "ns-stub-own")
	adding := newDatabase(newDB, orgOne)
	adding.Namespace = "ns-the-add-chose"
	if id, err := addContainerDatabase(t, store, adding, project.ID, false); err != nil || id != stubDB {
		t.Fatalf("the add must fill the stub: %q %v", id, err)
	}
	if adding.Namespace != "ns-stub-own" {
		t.Fatalf("the add was left to build in %q, not the stub's namespace", adding.Namespace)
	}
}

// EXC-946: a read replica never fills a database-less stub. It is refused, and the stub stays for the add
// that is allowed to fill it.
func replicaAddNeverFillsAStub(t *testing.T, store storage.ProjectWriteStore) {
	project := containerWithStub(t, store, shopSpace)
	id, err := addContainerDatabase(t, store, newReplica("db-rep", orgOne, stubDB), project.ID, true)
	if err == nil || id == stubDB {
		t.Fatalf("a replica add into a container holding a stub answered %q, %v", id, err)
	}
	if id, err := addContainerDatabase(t, store, newDatabase(newDB, orgOne), project.ID, false); err != nil || id != stubDB {
		t.Fatalf("the stub must still be there to fill: %q %v", id, err)
	}
}

// EXC-943: a container made by the API is native, and keeps why its last add failed until the next add clears it.
func addFailureRecordedAndCleared(t *testing.T, store storage.ProjectWriteStore) {
	ctx := context.Background()
	project := newProject(orgOne)
	write(t, store, func(w storage.ProjectWriter) error { return w.CreateProject(ctx, project) })
	if found, err := store.FindProject(ctx, project.ID); err != nil || !found.Native || found.AddFailureReason != "" || found.AddFailureAt != nil {
		t.Fatalf("a new container: %+v %v, want native with no failure", found, err)
	}
	write(t, store, func(w storage.ProjectWriter) error { return w.RecordAddFailure(ctx, project.ID, "no room on any node") })
	if found, _ := store.FindProject(ctx, project.ID); found.AddFailureReason != "no room on any node" || found.AddFailureAt == nil {
		t.Fatalf("after a failed add: %+v", found)
	}
	write(t, store, func(w storage.ProjectWriter) error { return w.RecordAddFailure(ctx, project.ID, "") })
	if found, _ := store.FindProject(ctx, project.ID); found.AddFailureReason != "" || found.AddFailureAt != nil {
		t.Fatalf("after the next add: %+v, want the failure cleared", found)
	}
	err := store.WithV2Writer(ctx, func(w storage.ProjectWriter) error { return w.RecordAddFailure(ctx, someID, "x") })
	if !errors.Is(err, storage.ErrContainerNotFound) {
		t.Fatalf("a container that is not there: %v", err)
	}
	if err := store.BareProjectWriter().RecordAddFailure(ctx, project.ID, "x"); !errors.Is(err, storage.ErrV2WriteOutsideTransaction) {
		t.Fatalf("outside a transaction: %v", err)
	}
}
