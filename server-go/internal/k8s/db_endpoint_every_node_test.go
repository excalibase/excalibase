package k8s

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestEnsurePublicDBServiceHoldsTheNodePortItIsGiven(t *testing.T) {
	c := newFakeClient(cnpgReadWriteService())
	ctx := context.Background()
	spec := dbEndpointSpec()
	spec.NodePort = spec.Port

	if err := c.EnsurePublicDBService(ctx, dbEndpointNS, spec); err != nil {
		t.Fatalf("EnsurePublicDBService: %v", err)
	}

	svc, _ := c.clientset.CoreV1().Services(dbEndpointNS).Get(ctx, dbEndpointSvcName, metav1.GetOptions{})
	if got := svc.Spec.Ports[0].NodePort; int(got) != spec.Port {
		t.Fatalf("node port = %d, want %d", got, spec.Port)
	}
}

// Another Service may already hold the number; the database stays reachable on the shared address.
func TestEnsurePublicDBServiceWithoutItsNodePortWhenTaken(t *testing.T) {
	c := newFakeClient(cnpgReadWriteService())
	ctx := context.Background()
	c.clientset.(*fake.Clientset).PrependReactor("create", "services", func(action k8stesting.Action) (bool, runtime.Object, error) {
		svc := action.(k8stesting.CreateAction).GetObject().(*corev1.Service)
		if svc.Spec.Ports[0].NodePort == 0 {
			return false, nil, nil
		}
		return true, nil, apierrors.NewInvalid(corev1.SchemeGroupVersion.WithKind("Service").GroupKind(), svc.Name,
			field.ErrorList{field.Invalid(field.NewPath("spec", "ports").Index(0).Child("nodePort"), svc.Spec.Ports[0].NodePort, "provided port is already allocated")})
	})
	spec := dbEndpointSpec()
	spec.NodePort = spec.Port

	if err := c.EnsurePublicDBService(ctx, dbEndpointNS, spec); err != nil {
		t.Fatalf("EnsurePublicDBService: %v", err)
	}

	svc, err := c.clientset.CoreV1().Services(dbEndpointNS).Get(ctx, dbEndpointSvcName, metav1.GetOptions{})
	if err != nil || svc.Spec.Ports[0].NodePort != 0 {
		t.Fatalf("service %v, %v: want it without a node port", svc, err)
	}
}
