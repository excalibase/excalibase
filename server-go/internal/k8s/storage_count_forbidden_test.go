package k8s

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
)

func countNamespace(name string, age time.Duration) *corev1.Namespace {
	return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name: name, Labels: map[string]string{"excalibase.io/type": "project"},
		CreationTimestamp: metav1.NewTime(time.Now().Add(-age)),
	}}
}

func countBinding(namespace string) *rbacv1.RoleBinding {
	return &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: ProjectRoleBindingName, Namespace: namespace}}
}

// EXC-1198: a namespace that is just being made refuses the read until provisioning is bound in it. It holds
// no cluster yet; every other refusal still stops the count, or taken room would be given away.
func TestStorageAllocated_ARefusedClusterReadIsNothingHeldOnlyWhileNothingCanBeThere(t *testing.T) {
	young, old := countNamespace("p", 5*time.Second), countNamespace("p", time.Hour)
	for name, tc := range map[string]struct {
		objects  []runtime.Object
		resource string
		refusals int
		gone     bool
		fails    bool
	}{
		"young and not bound yet":          {objects: []runtime.Object{young}, resource: "clusters", refusals: 99},
		"young, MySQL not bound yet":       {objects: []runtime.Object{young}, resource: "mysqlclusters", refusals: 99},
		"bound, in force on a second read": {objects: []runtime.Object{young, countBinding("p")}, resource: "clusters", refusals: 1},
		"gone meanwhile":                   {objects: []runtime.Object{old}, resource: "clusters", refusals: 99, gone: true},
		"old and not bound":                {objects: []runtime.Object{old}, resource: "clusters", refusals: 99, fails: true},
		"old, MySQL refused":               {objects: []runtime.Object{old}, resource: "mysqlclusters", refusals: 99, fails: true},
		"young, bound and still refused":   {objects: []runtime.Object{young, countBinding("p")}, resource: "clusters", refusals: 99, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			c, clientset, dyn := budgetFakeClient(tc.objects...)
			refuseClusterList(clientset, dyn, tc.resource, tc.refusals, tc.gone)
			allocation, err := c.WithMySQL(true).StorageAllocated(context.Background())
			if tc.fails != (err != nil) || allocation.PendingBytes != 0 {
				t.Fatalf("pending %d, err %v; want failure %v", allocation.PendingBytes, err, tc.fails)
			}
			if err != nil && !strings.Contains(err.Error(), "forbidden") {
				t.Fatalf("the cause is lost: %v", err)
			}
		})
	}
}

// refuseClusterList forbids the first refusals lists of resource; gone removes namespace "p" meanwhile.
func refuseClusterList(clientset *fake.Clientset, dyn *dynamicfake.FakeDynamicClient, resource string, refusals int, gone bool) {
	refused := 0
	dyn.PrependReactor("list", resource, func(action clienttesting.Action) (bool, runtime.Object, error) {
		if refused >= refusals {
			return false, nil, nil
		}
		refused++
		if gone {
			_ = clientset.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("namespaces"), "", "p")
		}
		return true, nil, apierrors.NewForbidden(action.GetResource().GroupResource(), "", nil)
	})
}

// Only a refusal is told apart: any other failure to list, even in a namespace just made, fails the count.
func TestStorageAllocated_AnotherFailureIsNotTreatedAsARefusal(t *testing.T) {
	c, _, dyn := budgetFakeClient(countNamespace("p", time.Second))
	dyn.PrependReactor("list", "clusters", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewInternalError(errors.New("etcd is away"))
	})
	if _, err := c.StorageAllocated(context.Background()); err == nil {
		t.Fatal("an unreadable namespace was counted as holding nothing")
	}
}

// A namespace that started going after the project list was read holds nothing.
func TestStorageAllocated_ATerminatingNamespaceThatRefusesHoldsNothing(t *testing.T) {
	c, clientset, dyn := budgetFakeClient(countNamespace("p", time.Hour))
	dyn.PrependReactor("list", "clusters", func(action clienttesting.Action) (bool, runtime.Object, error) {
		going := countNamespace("p", time.Hour)
		going.DeletionTimestamp = &metav1.Time{Time: time.Now()}
		if err := clientset.Tracker().Update(corev1.SchemeGroupVersion.WithResource("namespaces"), going, ""); err != nil {
			t.Error(err)
		}
		return true, nil, apierrors.NewForbidden(action.GetResource().GroupResource(), "", nil)
	})
	if _, err := c.StorageAllocated(context.Background()); err != nil {
		t.Fatal(err)
	}
}
