package storagebudget_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
)

type fixedCapacity int64

func (c fixedCapacity) Capacity(context.Context) (int64, error) { return int64(c), nil }

// newInstall is a cluster where, as on a real one, a project namespace refuses the cluster read until
// provisioning's binding is in it.
func newInstall() (*fake.Clientset, *dynamicfake.FakeDynamicClient, *k8s.Client) {
	clientset := fake.NewSimpleClientset()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		k8s.CNPGClusterGVR: "ClusterList", k8s.MOCOClusterGVR: "MySQLClusterList",
	})
	refuseUnbound := func(action clienttesting.Action) (bool, runtime.Object, error) {
		bindings := rbacv1.SchemeGroupVersion.WithResource("rolebindings")
		if _, err := clientset.Tracker().Get(bindings, action.GetNamespace(), k8s.ProjectRoleBindingName); err != nil {
			return true, nil, apierrors.NewForbidden(action.GetResource().GroupResource(), "", errors.New("User cannot list"))
		}
		return false, nil, nil
	}
	dyn.PrependReactor("list", "clusters", refuseUnbound)
	dyn.PrependReactor("list", "mysqlclusters", refuseUnbound)
	return clientset, dyn, k8s.NewClientFromInterfaces(clientset, dyn).WithMySQL(true)
}

func createDatabase(ctx context.Context, clientset *fake.Clientset, dyn *dynamicfake.FakeDynamicClient, budget *storagebudget.Budget, i int) error {
	name := fmt.Sprintf("p%d", i)
	_, err := clientset.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name: name, Labels: map[string]string{"excalibase.io/type": "project"}, CreationTimestamp: metav1.Now(),
	}}, metav1.CreateOptions{})
	if err != nil {
		return err
	}
	// The early check a request gets, while this and other namespaces are still unbound.
	if err := budget.Check(ctx, 10<<30, name); err != nil && !errors.Is(err, storagebudget.ErrExceeded) {
		return err
	}
	time.Sleep(time.Duration(i) * time.Millisecond)
	_, err = clientset.RbacV1().RoleBindings(name).Create(ctx, &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: k8s.ProjectRoleBindingName}}, metav1.CreateOptions{})
	if err != nil {
		return err
	}
	cluster := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "postgresql.cnpg.io/v1", "kind": "Cluster",
		"metadata": map[string]interface{}{"name": name, "namespace": name},
		"spec":     map[string]interface{}{"instances": int64(1), "storage": map[string]interface{}{"size": "10Gi"}},
	}}
	return budget.Reserve(ctx, 10<<30, name, func() error {
		_, err := dyn.Resource(k8s.CNPGClusterGVR).Namespace(name).Create(ctx, cluster, metav1.CreateOptions{})
		return err
	})
}

// EXC-1198: ten creates at once, while new namespaces refuse the read for a moment. None fails for another's
// namespace, and no more are admitted than there is room for.
func TestTenCreatesAtOnceNeverFailOnAnothersNewNamespace(t *testing.T) {
	for room, admitted := range map[int64]int{100 << 30: 10, 35 << 30: 3} {
		clientset, dyn, client := newInstall()
		budget := storagebudget.New(storagebudget.NewClusterSource(fixedCapacity(room), client), 100)
		var wait sync.WaitGroup
		results := make([]error, 10)
		for i := range results {
			wait.Go(func() { results[i] = createDatabase(context.Background(), clientset, dyn, budget, i) })
		}
		wait.Wait()
		made := 0
		for _, err := range results {
			switch {
			case err == nil:
				made++
			case !errors.Is(err, storagebudget.ErrExceeded):
				t.Errorf("room %d: %v", room, err)
			}
		}
		if made != admitted {
			t.Errorf("room %d: %d admitted, want %d", room, made, admitted)
		}
	}
}

// EXC-1198: a count that fails is our trouble. The caller reads one plain sentence, never the cluster's words.
func TestAFailedCountSaysNothingOfTheCluster(t *testing.T) {
	clientset, _, client := newInstall()
	old := metav1.NewTime(time.Now().Add(-time.Hour))
	if _, err := clientset.CoreV1().Namespaces().Create(context.Background(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name: "stuck", Labels: map[string]string{"excalibase.io/type": "project"}, CreationTimestamp: old,
	}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	budget := storagebudget.New(storagebudget.NewClusterSource(fixedCapacity(1<<40), client), 100)
	var seen []error
	budget.OnCount(func(err error) { seen = append(seen, err) })
	for name, call := range map[string]func() error{
		"check":   func() error { return budget.Check(context.Background(), 1, "x") },
		"reserve": func() error { return budget.Reserve(context.Background(), 1, "x", func() error { return nil }) },
		"report":  func() error { _, err := budget.Report(context.Background()); return err },
	} {
		err := call()
		if !errors.Is(err, storagebudget.ErrCountFailed) || err.Error() != storagebudget.ErrCountFailed.Error() {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(seen) != 3 || seen[0] == nil || !strings.Contains(seen[0].Error(), "stuck") {
		t.Errorf("staff were told %v", seen)
	}
}

// A caller who gave up is not a count that failed: staff are not alerted for it.
func TestACallerWhoGaveUpRaisesNoCountAlert(t *testing.T) {
	_, _, client := newInstall()
	budget := storagebudget.New(storagebudget.NewClusterSource(fixedCapacity(1<<40), client), 100)
	told := 0
	budget.OnCount(func(error) { told++ })
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	_, _ = budget.Report(gone)
	if told != 0 {
		t.Errorf("staff were told %d times", told)
	}
}
