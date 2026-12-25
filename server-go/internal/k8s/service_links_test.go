package k8s

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Kubernetes would otherwise put the names and addresses of the namespace's
// Services into the environment of customer code.
func TestRenderAppWorkloadTurnsServiceLinksOff(t *testing.T) {
	preview := fullApp()
	preview.ID, preview.Name, preview.PreviewOf = apphost.PreviewAppID("abc"), previewTestName, "app-01H"
	preview.Env = nil
	for name, app := range map[string]*apphost.App{"app": fullApp(), "preview": preview} {
		spec := mustRender(t, app, newResolver()).Deployment.Spec.Template.Spec
		if spec.EnableServiceLinks == nil || *spec.EnableServiceLinks {
			t.Errorf("%s: service links must be explicitly off", name)
		}
	}
}

func serviceLinksOff(dep *appsv1.Deployment) bool {
	links := dep.Spec.Template.Spec.EnableServiceLinks
	return links != nil && !*links
}

// A runtime made before service links were turned off keeps its pods until
// something else replaces them: the setting alone must not roll a running runtime.
func TestEnsureDenoRuntime_ServiceLinksWaitForARolloutThatHappensAnyway(t *testing.T) {
	for name, tc := range map[string]struct {
		image string
		rolls bool
	}{
		"nothing else changed": {egressImage, false},
		"the image moved":      {newRuntime, true},
	} {
		t.Run(name, func(t *testing.T) {
			c := newFakeClient()
			ensureWithSpec(t, c)
			old := denoDeployment(t, c)
			old.Spec.Template.Spec.EnableServiceLinks = nil
			if _, err := c.clientset.AppsV1().Deployments(egressNS).Update(context.Background(), old, metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			if err := c.EnsureDenoRuntime(context.Background(), egressNS, DenoRuntimeSpec{Image: tc.image, RuntimeSecret: "s"}); err != nil {
				t.Fatal(err)
			}
			if got := serviceLinksOff(denoDeployment(t, c)); got != tc.rolls {
				t.Fatalf("service links off = %v, want %v", got, tc.rolls)
			}
		})
	}
}

// Function code is customer code: a new runtime gets no service links.
func TestEnsureDenoRuntime_NewRuntimeHasNoServiceLinks(t *testing.T) {
	c := newFakeClient()
	ensureWithSpec(t, c)
	if !serviceLinksOff(denoDeployment(t, c)) {
		t.Fatal("service links must be explicitly off")
	}
}
