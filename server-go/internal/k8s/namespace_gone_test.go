package k8s

import (
	"context"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// namespaceAnswering is a client whose namespace read answers as the API server would.
func namespaceAnswering(t *testing.T, answer error, objects ...runtime.Object) *Client {
	t.Helper()
	clientset := fake.NewSimpleClientset(objects...)
	if answer != nil {
		clientset.PrependReactor("get", "namespaces", func(clienttesting.Action) (bool, runtime.Object, error) {
			return true, nil, answer
		})
	}
	return NewClientFromInterfaces(clientset, nil)
}

// A namespace counts as gone only when the API server says the namespace itself does not exist. Every other answer —
// forbidden, a timeout, any failure, a namespace that is still Terminating — leaves it not gone, because what cannot
// be read is not what is absent.
func TestNamespaceGone_OnlyANotFoundOnTheNamespaceItselfCountsAsGone(t *testing.T) {
	now := metav1.Now()
	resource := schema.GroupResource{Resource: "namespaces"}
	cases := map[string]struct {
		client *Client
		want   bool
	}{
		"not found":      {namespaceAnswering(t, apierrors.NewNotFound(resource, "ns-x")), true},
		"forbidden":      {namespaceAnswering(t, apierrors.NewForbidden(resource, "ns-x", errors.New("no"))), false},
		"timeout":        {namespaceAnswering(t, context.DeadlineExceeded), false},
		"server timeout": {namespaceAnswering(t, apierrors.NewTimeoutError("slow", 1)), false},
		"unavailable":    {namespaceAnswering(t, apierrors.NewServiceUnavailable("down")), false},
		"present":        {namespaceAnswering(t, nil, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns-x"}}), false},
		"terminating": {namespaceAnswering(t, nil, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name: "ns-x", DeletionTimestamp: &now, Finalizers: []string{"kubernetes"}}}), false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := NamespaceGone(context.Background(), tc.client, "ns-x"); got != tc.want {
				t.Fatalf("NamespaceGone = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestNamespaceGone_NothingToAskIsNotGone(t *testing.T) {
	if NamespaceGone(context.Background(), nil, "ns-x") {
		t.Error("with no client there is no confirmation")
	}
	if NamespaceGone(context.Background(), namespaceAnswering(t, apierrors.NewNotFound(schema.GroupResource{Resource: "namespaces"}, "")), "") {
		t.Error("a project that records no namespace has nothing confirmed gone")
	}
}

// The background loops stay quiet only for a project that is being removed: a live project that lost its namespace
// is a real fault and keeps its errors.
func TestDeletedProjectNamespaceGone_OnlyForAProjectBeingRemoved(t *testing.T) {
	gone := namespaceAnswering(t, apierrors.NewNotFound(schema.GroupResource{Resource: "namespaces"}, "ns-x"))
	for status, want := range map[string]bool{
		string(domain.StatusDeleting):             true,
		string(domain.StatusBackupsPendingDelete): true,
		string(domain.StageFailed):                true,
		string(domain.StatusActive):               false,
		string(domain.StatusPaused):               false,
		string(domain.StatusPendingDeletion):      false,
	} {
		inst := &domain.DatabaseInstance{ProjectID: "p", Namespace: "ns-x", Status: status}
		if got := DeletedProjectNamespaceGone(context.Background(), gone, inst); got != want {
			t.Errorf("status %s: got %v, want %v", status, got, want)
		}
	}
	forbidden := namespaceAnswering(t, apierrors.NewForbidden(schema.GroupResource{Resource: "namespaces"}, "ns-x", errors.New("no")))
	if DeletedProjectNamespaceGone(context.Background(), forbidden, &domain.DatabaseInstance{Namespace: "ns-x", Status: string(domain.StatusDeleting)}) {
		t.Error("a forbidden answer never counts as gone")
	}
	if DeletedProjectNamespaceGone(context.Background(), gone, nil) {
		t.Error("no project, nothing to leave alone")
	}
}
