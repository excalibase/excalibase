package k8s

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Another app with running copies is never taken for this app's, whichever of the two is newer.
func TestAppWorkloadName_NeverNamesAnotherAppsCopies(t *testing.T) {
	ctx := context.Background()
	c, clientset := newLifecycleFakeClient()
	app, other := fullApp(), fullApp()
	other.ID, other.Name, other.Env = "app-other", "other", nil
	deployedApp(t, c, app)
	deployedApp(t, c, other)
	dep := readDeployment(t, c, other)
	dep.CreationTimestamp = metav1.NewTime(time.Now())
	if _, err := clientset.AppsV1().Deployments(testNamespace).Update(ctx, dep, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, asked := range []string{"renamed", "other"} {
		if got, err := c.AppWorkloadName(ctx, testNamespace, app.ID, asked); err != nil || got != app.Name {
			t.Errorf("renamed to %s: the copies are those of %q (%v), want %q", asked, got, err, app.Name)
		}
	}
	if got, err := c.AppWorkloadName(ctx, testNamespace, "app-none", "other"); err != nil || got != "other" {
		t.Errorf("an app with no copies: %q (%v)", got, err)
	}
}
