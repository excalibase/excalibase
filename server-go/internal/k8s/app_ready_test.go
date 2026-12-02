package k8s

import (
	"context"
	"errors"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestAppReadyReplicas_CountsACopyBeforeItHasStayedReadyForMinReadySeconds(t *testing.T) {
	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "app-web", Namespace: testNamespace},
		Status: appsv1.DeploymentStatus{ReadyReplicas: 1, AvailableReplicas: 0}}
	client := &Client{clientset: fake.NewSimpleClientset(dep)}
	ready, err := client.AppReadyReplicas(context.Background(), testNamespace, "app-web")
	if err != nil || ready != 1 {
		t.Errorf("ready %d, %v: traffic reaches a ready copy at once", ready, err)
	}
	available, _ := client.AppAvailableReplicas(context.Background(), testNamespace, "app-web")
	if available != 0 {
		t.Errorf("setup: available %d", available)
	}
}

func TestAppReadyReplicas_NoDeploymentIsZero(t *testing.T) {
	client := &Client{clientset: fake.NewSimpleClientset()}
	if ready, err := client.AppReadyReplicas(context.Background(), testNamespace, "app-web"); err != nil || ready != 0 {
		t.Errorf("ready %d, %v", ready, err)
	}
}

func TestAppReadyReplicas_AReadFailureIsReturned(t *testing.T) {
	clientset := fake.NewSimpleClientset()
	clientset.PrependReactor("get", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("api server down")
	})
	client := &Client{clientset: clientset}
	if _, err := client.AppReadyReplicas(context.Background(), testNamespace, "app-web"); err == nil {
		t.Error("an unreadable Deployment is not zero ready copies")
	}
}
