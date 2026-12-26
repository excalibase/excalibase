package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type keepInstances struct {
	storage.InstanceStore
	world *keepWorld
}

func (i keepInstances) FindByProjectID(string) (*domain.DatabaseInstance, error) {
	return i.world.instance, i.world.fail("instance")
}

type keepApps struct {
	apphost.Store
	world *keepWorld
}

func (a keepApps) List(string) ([]*apphost.App, error) { return a.world.apps, a.world.fail("apps") }

type keepWorld struct {
	functions keepFunctions
	instance  *domain.DatabaseInstance
	replicas  []*domain.DatabaseInstance
	apps      []*apphost.App
	failing   string
}

func (w *keepWorld) FindReplicasOf(string) ([]*domain.DatabaseInstance, error) {
	return w.replicas, w.fail("replicas")
}
func (w *keepWorld) fail(what string) error {
	if w.failing == what {
		return errors.New(what + " down")
	}
	return nil
}

type keepFunctions struct {
	edgefn.Store
	world *keepWorld
	list  []*edgefn.Function
}

func (f keepFunctions) List(string) ([]*edgefn.Function, error) {
	return f.list, f.world.fail("functions")
}

func TestKeepAwakeReason(t *testing.T) {
	reference := func(name string) []*apphost.App {
		return []*apphost.App{{Env: []apphost.EnvVar{{Name: "DB", Kind: apphost.KindReference,
			Reference: &apphost.ReferenceTarget{SourceKind: apphost.SourceDatabase, SourceName: name, Variable: "PGHOST"}}}}}
	}
	cases := map[string]struct {
		change func(*keepWorld)
		want   string
	}{
		"a bare database":    {func(*keepWorld) {}, ""},
		"a source":           {func(w *keepWorld) { w.replicas = []*domain.DatabaseInstance{{}} }, KeepAwakeReplica},
		"a replica":          {func(w *keepWorld) { w.instance.Kind = domain.KindReadReplica }, KeepAwakeReplica},
		"a function":         {func(w *keepWorld) { w.functions.list = []*edgefn.Function{{}} }, KeepAwakeFunction},
		"an app's reference": {func(w *keepWorld) { w.apps = reference("app") }, KeepAwakeApp},
		"another database":   {func(w *keepWorld) { w.apps = reference("other") }, ""},
		"an app being deleted": {func(w *keepWorld) {
			w.apps = reference("app")
			w.apps[0].Status = apphost.StatusDeleting
		}, KeepAwakeDeletingApp},
		"a live app beside a deleted one": {func(w *keepWorld) {
			w.apps = append(reference("app"), reference("app")...)
			w.apps[0].Status = apphost.StatusDeleting
		}, KeepAwakeApp},
		"a preview's secret": {func(w *keepWorld) {
			w.apps = []*apphost.App{{Env: []apphost.EnvVar{{Name: "DATABASE_URL", Kind: apphost.KindSecret}}}}
		}, KeepAwakeApp},
		"an app without one": {func(w *keepWorld) { w.apps = []*apphost.App{{Env: []apphost.EnvVar{{Name: "PORT"}}}} }, ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			world := &keepWorld{instance: &domain.DatabaseInstance{ProjectID: "a", DatabaseName: "app"}}
			world.functions.world = world
			tc.change(world)
			rules, err := NewKeepAwakeRules(keepInstances{world: world}, world, keepApps{world: world}, world.functions, nil)
			if err != nil {
				t.Fatal(err)
			}
			got, err := rules.Reason(context.Background(), "a")
			if err != nil || got != tc.want {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestKeepAwakeReasonNeverReadsAFailureAsNoReason(t *testing.T) {
	for _, failing := range []string{"instance", "replicas", "functions", "apps", "missing"} {
		t.Run(failing, func(t *testing.T) {
			world := &keepWorld{instance: &domain.DatabaseInstance{ProjectID: "a"}, failing: failing}
			world.functions.world = world
			if failing == "missing" {
				world.instance = nil
			}
			rules, _ := NewKeepAwakeRules(keepInstances{world: world}, world, keepApps{world: world}, world.functions, nil)
			if _, err := rules.Reason(context.Background(), "a"); err == nil {
				t.Fatal("no error")
			}
		})
	}
	if _, err := NewKeepAwakeRules(nil, nil, nil, nil, nil); err == nil {
		t.Fatal("accepted without stores")
	}
}

// appsOf are the apps of one project only.
type appsOf struct {
	apphost.Store
	owner string
	apps  []*apphost.App
}

func (a appsOf) List(projectID string) ([]*apphost.App, error) {
	if projectID != a.owner {
		return nil, nil
	}
	return a.apps, nil
}

// An app runs under its container's first database and may name any other of
// that container: the one it names stays awake, and only that one.
func TestKeepAwakeSeesTheAppOfAnotherDatabaseOfTheContainer(t *testing.T) {
	f := newAppDatabasesFixture(t)
	world := &keepWorld{}
	world.functions.world = world
	reference := &apphost.ReferenceTarget{SourceKind: apphost.SourceDatabase, SourceName: appDBOrders, Variable: "PGHOST"}
	apps := appsOf{owner: appDBFirst, apps: []*apphost.App{{Env: []apphost.EnvVar{{Name: "DB", Kind: apphost.KindReference, Reference: reference}}}}}
	rules, err := NewKeepAwakeRules(f.instances, world, apps, world.functions, f.finder(true))
	if err != nil {
		t.Fatal(err)
	}
	for project, want := range map[string]string{appDBSecond: KeepAwakeApp, appDBFirst: "", appDBOther: ""} {
		got, err := rules.Reason(context.Background(), project)
		if err != nil || got != want {
			t.Errorf("%s: %q, %v; want %q", project, got, err, want)
		}
	}
}
