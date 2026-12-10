package service

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

type fixedURLResolver struct{}

func (fixedURLResolver) ResolveReference(string, apphost.ResolvedReference) (string, error) {
	return "postgresql://u:p@db:5432/appdb?sslmode=require", nil
}
func (fixedURLResolver) ResolveSecret(string, apphost.SecretRef) (string, error) {
	return "", fmt.Errorf("no secrets here")
}

func (fixedURLResolver) ResolveShared(string, string) (string, error) {
	return "", apphost.ErrSharedVariableUnknown
}

// deployInContainer deploys an app that uses its database, from the first database of a container.
func deployInContainer(t *testing.T, on bool) (string, string) {
	t.Helper()
	app := sampleDeployApp()
	app.Env = []apphost.EnvVar{{Name: "DATABASE_URL", Kind: apphost.KindReference, Reference: &apphost.ReferenceTarget{
		SourceKind: apphost.SourceDatabase, SourceName: "appdb", Variable: "DATABASE_URL",
	}}}
	svc, _, kube := newDeployTestService(t, app)
	svc.resolver = fixedURLResolver{}
	containers := fakestore.NewProjects()
	project := &domain.Project{OrgID: "org1", Name: "shop", Namespace: testDeployNamespace}
	inst := svc.instances.(*fakestore.Instances).Items[app.ProjectID]
	if err := containers.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		if err := w.CreateProject(context.Background(), project); err != nil {
			return err
		}
		return w.InsertDatabase(context.Background(), inst, project.ID)
	}); err != nil {
		t.Fatal(err)
	}
	flags := features.NewStatic()
	if on {
		flags = features.NewStatic(features.MultiDatabase)
	}
	svc.SetAppDatabases(NewAppDatabases(svc.instances, containers, flags))
	if _, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1"); err != nil {
		t.Fatalf("DeployApp: %v", err)
	}
	workload := kube.AppWorkloads[rolloutKey(app, testDeployNamespace)]
	if workload == nil || workload.EgressPolicy == nil {
		t.Fatal("the workload and its egress policy should have been applied")
	}
	return fmt.Sprint(workload.EgressPolicy.Object["spec"]), project.ID
}

func TestDeployOpensEveryDatabaseOfTheContainerWithTheFlag(t *testing.T) {
	spec, containerID := deployInContainer(t, true)
	if !strings.Contains(spec, "excalibase.io/container:"+containerID) {
		t.Errorf("the app's fence must name its container's databases, got %s", spec)
	}
}

func TestDeployKeepsTheOneNamespaceFenceWithTheFlagOff(t *testing.T) {
	spec, _ := deployInContainer(t, false)
	if strings.Contains(spec, "excalibase.io/container") {
		t.Errorf("flag off: the fence must stay the project's own namespace, got %s", spec)
	}
}
