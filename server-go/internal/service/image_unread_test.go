package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/imagedigest"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// EXC-1386: a deploy that fails because the image could not be read says why, naming no inner place.
func TestAFailedImageReadSaysWhyWithoutInnerNames(t *testing.T) {
	const inner = "registry.excalibase.internal"
	for cause, want := range map[error]string{
		imagedigest.ErrUnavailable:    "the image registry did not answer",
		imagedigest.ErrNoSuchRegistry: "registry does not exist",
		imagedigest.ErrDenied:         "refused access",
		imagedigest.ErrNotFound:       "no longer in its registry",
		imagedigest.ErrRateLimited:    "limiting requests",
		imagedigest.ErrNotPublic:      "not a public address",
		imagedigest.ErrUnusable:       "cannot be used",
		errors.New("10.0.0.10 eof"):   "could not be read",
	} {
		app := sampleDeployApp()
		svc, deploys, _ := newDeployTestService(t, app)
		svc.SetImageVolumes(&fakeVolumeReader{err: fmt.Errorf("%w: %s", cause, inner)})

		returned, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
		if err != nil {
			t.Fatalf("DeployApp: %v", err)
		}
		got := deploys.getByID(returned.ID).FailureReason
		if !strings.HasPrefix(got, "Your app did not start: ") || !strings.Contains(got, want) {
			t.Errorf("%v: reason %q, want %q", cause, got, want)
		}
		if strings.Contains(got, inner) || strings.Contains(got, "10.0.") || strings.Contains(got, "sha256") {
			t.Errorf("%v: reason %q names an inner place", cause, got)
		}
	}
}

// gitBuiltApp is an app running an image the platform built, on the platform's registry.
func gitBuiltApp(t *testing.T) (*apphost.App, *AppDeployService, *fakeDeployStore, *k8s.MockClient, string) {
	t.Helper()
	app := sampleDeployApp()
	internal := testInternalRegistry(t)
	image, err := internal.Image(app.ProjectID, app.Name, resolvedDigest)
	if err != nil {
		t.Fatal(err)
	}
	svc, deploys, kube := newDeployTestService(t, app)
	svc.SetInternalRegistry(internal)
	return app, svc, deploys, kube, image
}

// EXC-1386: the customer saved no login for our registry, chose no image name and cannot make it public.
func TestAFailureOfOurOwnRegistryAsksForNothingTheCustomerCannotDo(t *testing.T) {
	refused := &fakeVolumeReader{err: fmt.Errorf("%w (registry.excalibase.internal)", imagedigest.ErrDenied)}
	notPulled := fmt.Errorf("%w: storefront ImagePullBackOff", k8s.ErrAppRollout)
	for name, fail := range map[string]func(*AppDeployService, *k8s.MockClient, *apphost.App){
		"the platform is refused": func(s *AppDeployService, _ *k8s.MockClient, _ *apphost.App) { s.SetImageVolumes(refused) },
		"a node is refused": func(_ *AppDeployService, kube *k8s.MockClient, app *apphost.App) {
			kube.AppRolloutErr[rolloutKey(app, testDeployNamespace)] = notPulled
		},
	} {
		app, svc, deploys, kube, image := gitBuiltApp(t)
		fail(svc, kube, app)
		deploy, err := svc.DeployImage(context.Background(), app.ProjectID, app.ID, image, gitBuildOrigin())
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := waitForDeployStatus(t, deploys, deploy.ID, apphost.DeployStatusFailed).FailureReason
		if !strings.HasPrefix(got, "Your app did not start: ") || !strings.Contains(got, "contact support") {
			t.Errorf("%s: %q", name, got)
		}
		for _, advice := range []string{"credential", "public", "image name", "registry.excalibase.internal"} {
			if strings.Contains(got, advice) {
				t.Errorf("%s: %q speaks of %q", name, got, advice)
			}
		}
	}
}

// readOnce reads the image for the new deploy and fails when the restore reads the old one.
type readOnce struct {
	fakeVolumeReader
	then error
}

func (r *readOnce) Volumes(ctx context.Context, image string, cred *apphost.RegistryCredential) (imagedigest.Declared, string, error) {
	declared, digest, err := r.fakeVolumeReader.Volumes(ctx, image, cred)
	r.fakeVolumeReader.err = r.then
	return declared, digest, err
}

// EXC-1386: an automatic restore whose image read fails gives the same plain reason.
func TestARestoreThatCannotReadTheImageSaysWhyWithoutInnerNames(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	seedServingDeploy(t, deploys, app, "ghcr.io/acme/storefront:1.4.1")
	kube.AppRolloutErr[rolloutKey(app, testDeployNamespace)] = fmt.Errorf("%w: boom", k8s.ErrAppRollout)
	svc.SetImageVolumes(&readOnce{then: fmt.Errorf("%w: registry.excalibase.internal", imagedigest.ErrUnavailable)})

	returned, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	failed := waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusFailed)
	got := reportOf(t, deploys, failed.ID).Rollback
	want := "Revision 1 could not be put back: the image registry did not answer. Try the deploy again in a few minutes."
	if got == nil || got.Outcome != apphost.RollbackFailed || got.Detail != want {
		t.Fatalf("rollback %+v, want %q", got, want)
	}
}
