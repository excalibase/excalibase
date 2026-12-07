package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

const (
	appDBFirst   = "proj-first1"
	appDBSecond  = "proj-second1"
	appDBOther   = "proj-other1"
	appDBOrg     = "org1"
	appDBOrders  = "orders"
	appDBBilling = "billing"
)

// appDatabasesFixture is project A (its first database, where its apps run, and a second one in a namespace
// of its own) and project B of the same org, whose database A's apps must never be given.
type appDatabasesFixture struct {
	instances  *fakestore.Instances
	containers *fakestore.Projects
	containerA string
	containerB string
}

func newAppDatabasesFixture(t *testing.T) *appDatabasesFixture {
	t.Helper()
	f := &appDatabasesFixture{instances: fakestore.NewInstances(), containers: fakestore.NewProjects()}
	f.containerA = f.addContainer(t, appDBOrg+"-"+appDBFirst)
	f.containerB = f.addContainer(t, appDBOrg+"-"+appDBOther)
	f.addDatabase(t, f.containerA, appDBFirst, resolverDatabase, appDBOrg+"-"+appDBFirst)
	f.addDatabase(t, f.containerA, appDBSecond, appDBOrders, appDBOrg+"-"+appDBSecond)
	f.addDatabase(t, f.containerB, appDBOther, appDBBilling, appDBOrg+"-"+appDBOther)
	return f
}

func (f *appDatabasesFixture) addContainer(t *testing.T, namespace string) string {
	t.Helper()
	project := &domain.Project{OrgID: appDBOrg, Name: namespace, Namespace: namespace}
	if err := f.containers.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		return w.CreateProject(context.Background(), project)
	}); err != nil {
		t.Fatal(err)
	}
	return project.ID
}

func (f *appDatabasesFixture) addDatabase(t *testing.T, containerID, id, name, namespace string) {
	t.Helper()
	inst := &domain.DatabaseInstance{ProjectID: id, OrgID: appDBOrg, DatabaseName: name, Namespace: namespace,
		Status: string(domain.StatusActive), SSLMode: "require"}
	if err := f.containers.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		return w.InsertDatabase(context.Background(), inst, containerID)
	}); err != nil {
		t.Fatal(err)
	}
	f.instances.Items[id] = inst
}

func (f *appDatabasesFixture) finder(on bool) *AppDatabases {
	flags := features.NewStatic()
	if on {
		flags = features.NewStatic(features.MultiDatabase)
	}
	return NewAppDatabases(f.instances, f.containers, flags)
}

func (f *appDatabasesFixture) foundID(t *testing.T, on bool, projectID, name string) string {
	t.Helper()
	inst, err := f.finder(on).Find(context.Background(), projectID, name)
	if err != nil {
		t.Fatalf("find: %v", err)
	}
	if inst == nil {
		return ""
	}
	return inst.ProjectID
}

func TestAppDatabasesFindTheProjectsOwnDatabaseWhateverTheFlag(t *testing.T) {
	f := newAppDatabasesFixture(t)
	for _, on := range []bool{false, true} {
		if got := f.foundID(t, on, appDBFirst, resolverDatabase); got != appDBFirst {
			t.Errorf("flag %v: own database = %q, want %q", on, got, appDBFirst)
		}
	}
}

func TestAppDatabasesFindASecondDatabaseOfTheContainerOnlyWithTheFlag(t *testing.T) {
	f := newAppDatabasesFixture(t)
	if got := f.foundID(t, true, appDBFirst, appDBOrders); got != appDBSecond {
		t.Errorf("flag on: second database = %q, want %q", got, appDBSecond)
	}
	if got := f.foundID(t, false, appDBFirst, appDBOrders); got != "" {
		t.Errorf("flag off: an app must reach only its project's own database, got %q", got)
	}
}

func TestAppDatabasesNeverFindAnotherProjectsDatabase(t *testing.T) {
	f := newAppDatabasesFixture(t)
	for _, on := range []bool{false, true} {
		if got := f.foundID(t, on, appDBFirst, appDBBilling); got != "" {
			t.Errorf("flag %v: project A's app was given project B's database %q", on, got)
		}
		if got := f.foundID(t, on, appDBOther, appDBOrders); got != "" {
			t.Errorf("flag %v: project B's app was given project A's second database %q", on, got)
		}
	}
}

func TestAppDatabasesNeverFindADatabaseOfAnotherOrgInTheContainer(t *testing.T) {
	f := newAppDatabasesFixture(t)
	f.instances.Items[appDBSecond].OrgID = "org2"
	if got := f.foundID(t, true, appDBFirst, appDBOrders); got != "" {
		t.Errorf("a database of another org was given out: %q", got)
	}
}

func TestAppDatabasesRefuseANameTwoDatabasesShare(t *testing.T) {
	f := newAppDatabasesFixture(t)
	f.addDatabase(t, f.containerA, "proj-third1", appDBOrders, appDBOrg+"-proj-third1")
	inst, err := f.finder(true).Find(context.Background(), appDBFirst, appDBOrders)
	if !errors.Is(err, ErrDatabaseNameAmbiguous) || inst != nil {
		t.Errorf("a name two databases share must be refused, not guessed: %v, %+v", err, inst)
	}
}

func TestAppDatabasesContainerOfOpensTheFenceOnlyWithTheFlag(t *testing.T) {
	f := newAppDatabasesFixture(t)
	got, err := f.finder(true).ContainerOf(context.Background(), appDBFirst)
	if err != nil || got != f.containerA {
		t.Errorf("flag on: container = %q (%v), want %q", got, err, f.containerA)
	}
	got, err = f.finder(false).ContainerOf(context.Background(), appDBFirst)
	if err != nil || got != "" {
		t.Errorf("flag off: the fence must stay the project's namespace, got %q (%v)", got, err)
	}
}

type brokenContainerReads struct{ *fakestore.Projects }

func (brokenContainerReads) ProjectForDatabase(context.Context, string) (*domain.Project, error) {
	return nil, errors.New("pq: connection refused")
}

func TestAppDatabasesFailWhenTheContainerCannotBeRead(t *testing.T) {
	f := newAppDatabasesFixture(t)
	finder := NewAppDatabases(f.instances, brokenContainerReads{f.containers}, features.NewStatic(features.MultiDatabase))
	if _, err := finder.Find(context.Background(), appDBFirst, appDBOrders); err == nil {
		t.Error("an unreadable container must fail the lookup, not answer no database")
	}
	if _, err := finder.ContainerOf(context.Background(), appDBFirst); err == nil {
		t.Error("an unreadable container must fail the deploy, not render a guessed fence")
	}
}

func TestAppDatabasesRefuseANameTheFirstDatabaseSharesWithASecond(t *testing.T) {
	f := newAppDatabasesFixture(t)
	f.addDatabase(t, f.containerA, "proj-third1", resolverDatabase, appDBOrg+"-proj-third1")
	inst, err := f.finder(true).Find(context.Background(), appDBFirst, resolverDatabase)
	if !errors.Is(err, ErrDatabaseNameAmbiguous) || inst != nil {
		t.Errorf("the first database's name shared with a second must be refused, not given the first: %v, %+v", err, inst)
	}
	if got := f.foundID(t, false, appDBFirst, resolverDatabase); got != appDBFirst {
		t.Errorf("flag off: the project's own database = %q, want %q", got, appDBFirst)
	}
}

func TestAppDatabasesGiveAProjectWithNoContainerItsOwnDatabase(t *testing.T) {
	f := newAppDatabasesFixture(t)
	f.instances.Items["proj-alone1"] = &domain.DatabaseInstance{ProjectID: "proj-alone1", OrgID: appDBOrg, DatabaseName: "alone"}
	if got := f.foundID(t, true, "proj-alone1", "alone"); got != "proj-alone1" {
		t.Errorf("flag on, no container: own database = %q", got)
	}
}

func (f *appDatabasesFixture) othersOf(t *testing.T, on bool, projectID string) []string {
	t.Helper()
	others, err := f.finder(on).OthersOf(context.Background(), projectID)
	if err != nil {
		t.Fatalf("others of %s: %v", projectID, err)
	}
	ids := make([]string, 0, len(others))
	for _, inst := range others {
		ids = append(ids, inst.ProjectID)
	}
	return ids
}

func TestAppDatabasesOthersOfAreTheContainersOtherDatabasesOnlyWithTheFlag(t *testing.T) {
	f := newAppDatabasesFixture(t)
	if got := f.othersOf(t, true, appDBFirst); len(got) != 1 || got[0] != appDBSecond {
		t.Errorf("flag on: the apps of A reach %v, want only A's second database", got)
	}
	if got := f.othersOf(t, false, appDBFirst); len(got) != 0 {
		t.Errorf("flag off: the apps of A reach %v besides their own database", got)
	}
	if got := f.othersOf(t, true, appDBOther); len(got) != 0 {
		t.Errorf("project B's apps reach %v, which is A's", got)
	}
}

func TestAppDatabasesOthersOfLeaveOutWhatAppsMustNotJoin(t *testing.T) {
	f := newAppDatabasesFixture(t)
	f.addDatabase(t, f.containerA, "proj-gone1", "gone", appDBOrg+"-proj-gone1")
	f.instances.Items["proj-gone1"].Status = string(domain.StatusDeleting)
	f.addDatabase(t, f.containerA, "proj-copy1", "copy", appDBOrg+"-proj-copy1")
	f.instances.Items["proj-copy1"].Kind = domain.KindReadReplica
	f.addDatabase(t, f.containerA, "proj-stranger1", "stranger", appDBOrg+"-proj-stranger1")
	f.instances.Items["proj-stranger1"].OrgID = "org2"
	f.addDatabase(t, f.containerA, "proj-unbuilt1", "unbuilt", "")
	if got := f.othersOf(t, true, appDBFirst); len(got) != 1 || got[0] != appDBSecond {
		t.Errorf("the apps of A reach %v; a database being deleted, a read replica, another org's and one with no container must be left out", got)
	}
}

func TestAppDatabasesOthersOfFailWhenTheContainerCannotBeRead(t *testing.T) {
	f := newAppDatabasesFixture(t)
	finder := NewAppDatabases(f.instances, brokenContainerReads{f.containers}, features.NewStatic(features.MultiDatabase))
	if _, err := finder.OthersOf(context.Background(), appDBFirst); err == nil {
		t.Error("an unreadable container must fail, not answer no other database")
	}
}
