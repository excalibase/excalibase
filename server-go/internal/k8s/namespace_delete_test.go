package k8s

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

const deletedNamespace = "org1-proj-1"

// unboundCluster refuses a namespace delete the way the API server does where provisioning holds no RoleBinding,
// which includes a namespace that does not exist: authorization answers before the lookup.
func unboundCluster(objects ...runtime.Object) (*Client, *fake.Clientset) {
	cs := fake.NewClientset(objects...)
	cs.PrependReactor("delete", "namespaces", func(k8stesting.Action) (bool, runtime.Object, error) {
		_, err := cs.Tracker().Get(rbacv1.SchemeGroupVersion.WithResource("rolebindings"), deletedNamespace, ProjectRoleBindingName)
		if err == nil {
			return false, nil, nil
		}
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "namespaces"}, deletedNamespace, errors.New("no binding"))
	})
	cs.PrependReactor("create", "selfsubjectaccessreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &authorizationv1.SelfSubjectAccessReview{Status: authorizationv1.SubjectAccessReviewStatus{Allowed: true}}, nil
	})
	client := &Client{clientset: cs, accessPoll: time.Millisecond, accessTimeout: time.Second}
	return client.WithProjectAccess(ProjectAccess{ClusterRole: "tenant", ServiceAccount: "provisioning-sa", Namespace: "platform"}), cs
}

func namespaceObject(kind string, terminating bool) *corev1.Namespace {
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: deletedNamespace, Labels: map[string]string{"excalibase.io/type": kind}}}
	if terminating {
		now := metav1.Now()
		ns.DeletionTimestamp = &now
	}
	return ns
}

func TestDeleteNamespaceThatDoesNotExistSucceedsWhenForbidden(t *testing.T) {
	client, _ := unboundCluster()
	if err := client.DeleteNamespace(context.Background(), deletedNamespace); err != nil {
		t.Fatalf("an absent namespace must count as deleted: %v", err)
	}
}

func TestDeleteNamespaceAlreadyTerminatingSucceedsWhenForbidden(t *testing.T) {
	client, cs := unboundCluster(namespaceObject("project", true))
	// The API server creates nothing in a terminating namespace.
	cs.PrependReactor("create", "rolebindings", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "rolebindings"}, ProjectRoleBindingName, errors.New("namespace is terminating"))
	})
	if err := client.DeleteNamespace(context.Background(), deletedNamespace); err != nil {
		t.Fatalf("a namespace on its way out must count as deleted: %v", err)
	}
}

// A create cut between the namespace and its binding leaves a namespace nothing could remove until a restart.
func TestDeleteProjectNamespaceWithoutBindingBindsAndDeletes(t *testing.T) {
	client, cs := unboundCluster(namespaceObject("project", false))
	if err := client.DeleteNamespace(context.Background(), deletedNamespace); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := cs.CoreV1().Namespaces().Get(context.Background(), deletedNamespace, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("the namespace is still there: %v", err)
	}
}

func TestDeleteNamespaceThatIsNotAProjectsStaysRefused(t *testing.T) {
	client, cs := unboundCluster(namespaceObject("platform", false))
	err := client.DeleteNamespace(context.Background(), deletedNamespace)
	if !apierrors.IsForbidden(err) {
		t.Fatalf("want the refusal, got %v", err)
	}
	bindings, listErr := cs.RbacV1().RoleBindings(deletedNamespace).List(context.Background(), metav1.ListOptions{})
	if listErr != nil || len(bindings.Items) != 0 {
		t.Fatalf("nothing may be bound outside a project namespace: %v %v", bindings, listErr)
	}
}

func TestDeleteNamespaceKeepsTheRefusalWhenTheNamespaceCannotBeRead(t *testing.T) {
	client, cs := unboundCluster()
	cs.PrependReactor("get", "namespaces", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewServiceUnavailable("api down")
	})
	err := client.DeleteNamespace(context.Background(), deletedNamespace)
	if !apierrors.IsForbidden(err) || !strings.Contains(err.Error(), "api down") {
		t.Fatalf("want the refusal and why the namespace could not be read, got %v", err)
	}
}
