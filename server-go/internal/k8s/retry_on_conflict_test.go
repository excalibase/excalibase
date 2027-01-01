package k8s

import (
	"context"
	"errors"
	"fmt"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// endsAt has the fake cluster answer a request as one whose caller's time ran out.
func endsAt(tracker *k8stesting.Fake, verb, resource string, ended error) {
	tracker.PrependReactor(verb, resource, func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("client rate limiter: %w", ended)
	})
}

// EXC-1552: a write whose request ended did not happen, and every place that writes again on a conflict says so.
func TestAWriteWhoseRequestEndedIsNotASuccess(t *testing.T) {
	ctx := context.Background()
	places := map[string]func(t *testing.T, ended error) error{
		"growing an app's disk": func(t *testing.T, ended error) error {
			c, app := deployedDiskOn(t, "expandable", true)
			endsAt(&c.clientset.(*fake.Clientset).Fake, "update", "persistentvolumeclaims", ended)
			return c.GrowAppDisk(ctx, testNamespace, app.ID, 0, "8Gi")
		},
		"changing an app's deployment": func(_ *testing.T, ended error) error {
			c := newFakeClient()
			endsAt(&c.clientset.(*fake.Clientset).Fake, "get", "deployments", ended)
			return c.updateAppDeployment(ctx, testNamespace, "app-web", func(*appsv1.Deployment) error { return nil })
		},
		"changing an app's service": func(_ *testing.T, ended error) error {
			c := newFakeClient()
			endsAt(&c.clientset.(*fake.Clientset).Fake, "get", "services", ended)
			return c.updateAppService(ctx, testNamespace, "web", "app-01H", func(*corev1.Service) error { return nil })
		},
		"showing the paused page": func(_ *testing.T, ended error) error {
			labels := map[string]string{"app": "web"}
			c := newFakeClient(&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "app-web", Namespace: testNamespace, Labels: labels}})
			endsAt(&c.clientset.(*fake.Clientset).Fake, "update", "services", ended)
			return c.pageAppServices(ctx, testNamespace, "app=web", true)
		},
		"the certificate of an app's address": func(t *testing.T, ended error) error {
			c, _ := newLifecycleFakeClient()
			endsAt(&c.dynamicClient.(*dynamicfake.FakeDynamicClient).Fake, "*", CertificateGVR.Resource, ended)
			return c.applyAppHostRoute(ctx, testNamespace, renderWithRoute(t, issuerRoute()))
		},
		"a read replica's login on its source": func(t *testing.T, ended error) error {
			c, _ := replicaClient(t, sourceCluster(t))
			endsAt(&c.dynamicClient.(*dynamicfake.FakeDynamicClient).Fake, "get", CNPGClusterGVR.Resource, ended)
			return c.changeSourceCluster(ctx, streamingSpec(), func(*unstructured.Unstructured) (bool, error) { return true, nil })
		},
		"a backup schedule": func(t *testing.T, ended error) error {
			m := NewMockClient()
			if err := m.ApplyCRD(ctx, CNPGScheduledBackupGVR, "ns", scheduleObject("a")); err != nil {
				t.Fatal(err)
			}
			m.UpdateCRDError = ended
			return UpsertCRD(ctx, m, CNPGScheduledBackupGVR, "ns", scheduleObject("b"))
		},
	}
	for name, write := range places {
		for _, ended := range []error{context.Canceled, context.DeadlineExceeded} {
			t.Run(name+"/"+ended.Error(), func(t *testing.T) {
				if err := write(t, ended); !errors.Is(err, ended) {
					t.Errorf("err = %v, want that the request ended", err)
				}
			})
		}
	}
}

func TestRetryOnConflict(t *testing.T) {
	conflict := apierrors.NewConflict(schema.GroupResource{Resource: "services"}, "web", errors.New("changed"))
	refused := errors.New("refused")
	tests := []struct {
		name    string
		answers []error
		want    error
		runs    int
	}{
		{"done at once", []error{nil}, nil, 1},
		{"again after a conflict", []error{conflict, nil}, nil, 2},
		{"another error is not tried again", []error{refused}, refused, 1},
		{"ended after a conflict", []error{conflict, context.Canceled}, context.Canceled, 2},
		{"conflicts to the end", []error{conflict, conflict, conflict, conflict, conflict}, conflict, 5},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runs := 0
			err := RetryOnConflict(func() error { runs++; return tt.answers[runs-1] })
			if !errors.Is(err, tt.want) || (tt.want == nil) != (err == nil) || runs != tt.runs {
				t.Errorf("err %v after %d runs, want %v after %d", err, runs, tt.want, tt.runs)
			}
		})
	}
}
