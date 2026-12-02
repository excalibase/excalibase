package k8s

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

var testAccess = ProjectAccess{
	ClusterRole:    "excalibase-provisioning-project",
	ServiceAccount: "provisioning-sa",
	Namespace:      "excalibase-platform",
}

// allowAfter makes SelfSubjectAccessReviews answer allowed from the n-th call on.
func allowAfter(clientset *fake.Clientset, n int) *int {
	calls := 0
	clientset.PrependReactor("create", "selfsubjectaccessreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
		calls++
		review := action.(k8stesting.CreateAction).GetObject().(*authorizationv1.SelfSubjectAccessReview).DeepCopy()
		review.Status.Allowed = calls >= n
		return true, review, nil
	})
	return &calls
}

func newAccessClient(t *testing.T, allowedFrom int) (*Client, *fake.Clientset, *int) {
	t.Helper()
	clientset := fake.NewSimpleClientset()
	calls := allowAfter(clientset, allowedFrom)
	client := NewClientFromInterfaces(clientset, dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())).
		WithProjectAccess(testAccess)
	client.accessPoll = time.Millisecond
	client.accessTimeout = 200 * time.Millisecond
	return client, clientset, calls
}

// Provisioning holds its tenant permissions only inside project namespaces: a
// RoleBinding in each, made as the namespace is created.
func TestCreateProjectNamespace_BindsProvisioningInsideTheNamespace(t *testing.T) {
	client, clientset, _ := newAccessClient(t, 1)
	if err := client.CreateProjectNamespace(context.Background(), testNS, "org"); err != nil {
		t.Fatalf("CreateProjectNamespace: %v", err)
	}
	binding, err := clientset.RbacV1().RoleBindings(testNS).Get(context.Background(), ProjectRoleBindingName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("no RoleBinding in the project namespace: %v", err)
	}
	wantRef := rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: testAccess.ClusterRole}
	if binding.RoleRef != wantRef {
		t.Errorf("roleRef %+v, want %+v", binding.RoleRef, wantRef)
	}
	wantSubjects := []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: testAccess.ServiceAccount, Namespace: testAccess.Namespace}}
	if len(binding.Subjects) != 1 || binding.Subjects[0] != wantSubjects[0] {
		t.Errorf("subjects %+v, want %+v", binding.Subjects, wantSubjects)
	}
}

// Everything after the namespace (policies, quota) is done with the binding's
// permissions, so the namespace is not handed back until they are in force.
func TestCreateProjectNamespace_WaitsUntilTheBindingIsInForce(t *testing.T) {
	client, clientset, calls := newAccessClient(t, 3)
	if err := client.CreateProjectNamespace(context.Background(), testNS, "org"); err != nil {
		t.Fatalf("CreateProjectNamespace: %v", err)
	}
	if *calls < 3 {
		t.Errorf("checked access %d times, want it to wait until allowed", *calls)
	}
	if _, err := clientset.NetworkingV1().NetworkPolicies(testNS).Get(context.Background(), namespaceDefaultDenyPolicy, metav1.GetOptions{}); err != nil {
		t.Errorf("isolation policy not applied after the binding took effect: %v", err)
	}
}

func TestCreateProjectNamespace_FailsWhenTheBindingNeverTakesEffect(t *testing.T) {
	client, _, _ := newAccessClient(t, 1<<30)
	err := client.CreateProjectNamespace(context.Background(), testNS, "org")
	if !errors.Is(err, ErrProjectAccessNotInForce) {
		t.Fatalf("want ErrProjectAccessNotInForce, got %v", err)
	}
}

// No configured identity is not a reason to skip the binding: the namespace
// would be one provisioning cannot manage.
func TestCreateProjectNamespace_RefusesWithoutProjectAccess(t *testing.T) {
	for name, access := range map[string]ProjectAccess{
		"nothing":      {},
		"no role":      {ServiceAccount: "provisioning-sa", Namespace: "excalibase-platform"},
		"no account":   {ClusterRole: "r", Namespace: "excalibase-platform"},
		"no namespace": {ClusterRole: "r", ServiceAccount: "provisioning-sa"},
	} {
		t.Run(name, func(t *testing.T) {
			clientset := fake.NewSimpleClientset()
			client := NewClientFromInterfaces(clientset, nil).WithProjectAccess(access)
			err := client.CreateProjectNamespace(context.Background(), testNS, "org")
			if !errors.Is(err, ErrProjectAccessUnset) {
				t.Fatalf("want ErrProjectAccessUnset, got %v", err)
			}
			if _, getErr := clientset.CoreV1().Namespaces().Get(context.Background(), testNS, metav1.GetOptions{}); getErr == nil {
				t.Error("created the namespace anyway")
			}
		})
	}
}

// A binding left by an earlier attempt is reused only if it grants exactly this.
func TestCreateProjectNamespace_RefusesAForeignBinding(t *testing.T) {
	client, clientset, _ := newAccessClient(t, 1)
	clientset.PrependReactor("create", "namespaces", func(action k8stesting.Action) (bool, runtime.Object, error) {
		foreign := &rbacv1.RoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: ProjectRoleBindingName, Namespace: testNS},
			RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "cluster-admin"},
		}
		if err := clientset.Tracker().Add(foreign); err != nil {
			t.Fatalf("seed binding: %v", err)
		}
		return false, nil, nil
	})
	err := client.CreateProjectNamespace(context.Background(), testNS, "org")
	if !errors.Is(err, ErrForeignProjectBinding) {
		t.Fatalf("want ErrForeignProjectBinding, got %v", err)
	}
}

func TestWithProjectAccess_LeavesTheOriginalUnchanged(t *testing.T) {
	original := NewClientFromInterfaces(fake.NewSimpleClientset(), nil)
	configured := original.WithProjectAccess(testAccess)
	if original.projectAccess != (ProjectAccess{}) {
		t.Error("WithProjectAccess changed the receiver")
	}
	if configured.projectAccess != testAccess {
		t.Errorf("configured access %+v", configured.projectAccess)
	}
}

// Once a namespace is gone or terminating, provisioning's binding in it is gone
// or going too.
func TestNamespaceDeleting(t *testing.T) {
	now := metav1.Now()
	client := newFakeClient(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "live"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "going", DeletionTimestamp: &now, Finalizers: []string{"kubernetes"}}},
	)
	for name, want := range map[string]bool{"live": false, "going": true, "gone": true} {
		got, err := client.NamespaceDeleting(context.Background(), name)
		if err != nil || got != want {
			t.Errorf("%s: got %v, %v; want %v", name, got, err, want)
		}
	}
}

func namespaceWithLabels(name string, labels map[string]string) *corev1.Namespace {
	return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels}}
}

// A namespace made before the tenant role existed has no binding, and only
// creating a namespace makes one; boot adds the missing ones.
func TestBackfillProjectAccess_BindsEveryProjectNamespaceThatLacksIt(t *testing.T) {
	client, clientset, _ := newAccessClient(t, 1)
	ctx := context.Background()
	project := map[string]string{"excalibase.io/type": "project", "excalibase.io/org": "org"}
	terminating := namespaceWithLabels("org-gone", project)
	now := metav1.Now()
	terminating.DeletionTimestamp = &now
	for _, ns := range []*corev1.Namespace{
		namespaceWithLabels("org-old-a", project), namespaceWithLabels("org-old-b", project),
		namespaceWithLabels("kube-system", nil), namespaceWithLabels("shared", map[string]string{"excalibase.io/type": "platform"}),
		terminating,
	} {
		if _, err := clientset.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := client.BackfillProjectAccess(ctx); err != nil {
		t.Fatalf("BackfillProjectAccess: %v", err)
	}
	for ns, want := range map[string]bool{"org-old-a": true, "org-old-b": true, "kube-system": false, "shared": false, "org-gone": false} {
		_, err := clientset.RbacV1().RoleBindings(ns).Get(ctx, ProjectRoleBindingName, metav1.GetOptions{})
		if got := err == nil; got != want {
			t.Errorf("%s: bound = %v, want %v", ns, got, want)
		}
	}
	// A second run changes nothing and does not fail on what exists.
	if _, err := client.BackfillProjectAccess(ctx); err != nil {
		t.Fatalf("second BackfillProjectAccess: %v", err)
	}
}

// One namespace that cannot be bound does not leave the rest unbound.
func TestBackfillProjectAccess_ReportsAForeignBindingAndKeepsGoing(t *testing.T) {
	client, clientset, _ := newAccessClient(t, 1)
	ctx := context.Background()
	project := map[string]string{"excalibase.io/type": "project", "excalibase.io/org": "org"}
	for _, name := range []string{"org-a", "org-b"} {
		if _, err := clientset.CoreV1().Namespaces().Create(ctx, namespaceWithLabels(name, project), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	foreign := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: ProjectRoleBindingName, Namespace: "org-a"},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "cluster-admin"},
		Subjects:   []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: "intruder", Namespace: "x"}},
	}
	if _, err := clientset.RbacV1().RoleBindings("org-a").Create(ctx, foreign, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.BackfillProjectAccess(ctx); !errors.Is(err, ErrForeignProjectBinding) {
		t.Fatalf("err = %v, want ErrForeignProjectBinding", err)
	}
	if _, err := clientset.RbacV1().RoleBindings("org-b").Get(ctx, ProjectRoleBindingName, metav1.GetOptions{}); err != nil {
		t.Errorf("org-b was left unbound: %v", err)
	}
}

func TestBackfillProjectAccess_NeedsConfiguredAccess(t *testing.T) {
	client := NewClientFromInterfaces(fake.NewSimpleClientset(), dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()))
	if _, err := client.BackfillProjectAccess(context.Background()); !errors.Is(err, ErrProjectAccessUnset) {
		t.Fatalf("err = %v, want ErrProjectAccessUnset", err)
	}
}

func projectLabels() map[string]string {
	return map[string]string{"excalibase.io/type": "project", "excalibase.io/org": "org"}
}

func seedProjectNamespaces(t *testing.T, clientset *fake.Clientset, count int) {
	t.Helper()
	for i := range count {
		ns := namespaceWithLabels(fmt.Sprintf("org-proj-%03d", i), projectLabels())
		if _, err := clientset.CoreV1().Namespaces().Create(context.Background(), ns, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBackfillProjectAccess_BindsManyNamespaces(t *testing.T) {
	client, clientset, _ := newAccessClient(t, 1)
	seedProjectNamespaces(t, clientset, 300)

	report, err := client.BackfillProjectAccess(context.Background())
	if err != nil {
		t.Fatalf("BackfillProjectAccess: %v", err)
	}
	if report.Bound != 300 || report.Failed != 0 {
		t.Errorf("report %+v, want 300 bound and none failed", report)
	}
	bindings, err := clientset.RbacV1().RoleBindings(metav1.NamespaceAll).List(context.Background(), metav1.ListOptions{})
	if err != nil || len(bindings.Items) != 300 {
		t.Errorf("bindings = %d, %v; want 300", len(bindings.Items), err)
	}
}

func TestBackfillProjectAccess_ReportCountsFailures(t *testing.T) {
	client, clientset, _ := newAccessClient(t, 1)
	seedProjectNamespaces(t, clientset, 5)
	foreign := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: ProjectRoleBindingName, Namespace: "org-proj-002"},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "cluster-admin"},
	}
	if _, err := clientset.RbacV1().RoleBindings("org-proj-002").Create(context.Background(), foreign, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	report, err := client.BackfillProjectAccess(context.Background())
	if !errors.Is(err, ErrForeignProjectBinding) {
		t.Fatalf("err = %v, want ErrForeignProjectBinding", err)
	}
	if report.Bound != 4 || report.Failed != 1 || report.Duration <= 0 {
		t.Errorf("report %+v, want 4 bound, 1 failed, a duration", report)
	}
	if !slices.Equal(report.FailedNamespaces, []string{"org-proj-002"}) {
		t.Errorf("failed namespaces %v, want org-proj-002", report.FailedNamespaces)
	}
}

// pass runs one namespaced request through the gate and reports whether it
// went out before the deadline.
func passesGate(t *testing.T, gate *accessGate, path string, within time.Duration) bool {
	t.Helper()
	reached := make(chan struct{})
	base := roundTripFunc(func(*http.Request) (*http.Response, error) {
		close(reached)
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	})
	req := httptest.NewRequest(http.MethodGet, path, nil)
	go func() { _, _ = gate.wrap(base).RoundTrip(req) }()
	select {
	case <-reached:
		return true
	case <-time.After(within):
		return false
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Until a namespace's binding is in force, a request into it waits rather than
// fails; other namespaces and the binding calls themselves go straight through.
func TestAccessGate_HoldsRequestsIntoANamespaceUntilItIsBound(t *testing.T) {
	gate := &accessGate{}
	gate.arm()
	podsInOld := "/api/v1/namespaces/org-old/pods"

	if passesGate(t, gate, podsInOld, 50*time.Millisecond) {
		t.Fatal("a request went through before the namespace list was known")
	}
	gate.expect([]string{"org-old", "org-other"})
	if passesGate(t, gate, podsInOld, 50*time.Millisecond) {
		t.Fatal("a request went into a namespace that is not bound yet")
	}
	for _, free := range []string{
		"/api/v1/namespaces/excalibase-platform/pods",
		"/api/v1/namespaces/org-old",
		"/api/v1/namespaces",
		"/apis/rbac.authorization.k8s.io/v1/namespaces/org-old/rolebindings",
	} {
		if !passesGate(t, gate, free, time.Second) {
			t.Errorf("%s was held", free)
		}
	}
	gate.release("org-old")
	if !passesGate(t, gate, podsInOld, time.Second) {
		t.Error("request still held after the namespace was bound")
	}
	if passesGate(t, gate, "/apis/networking.k8s.io/v1/namespaces/org-other/networkpolicies", 50*time.Millisecond) {
		t.Error("releasing one namespace released another")
	}
	gate.releaseAll()
	if !passesGate(t, gate, "/apis/networking.k8s.io/v1/namespaces/org-other/networkpolicies", time.Second) {
		t.Error("request still held after the backfill finished")
	}
}

func TestAccessGate_UnarmedPassesEverything(t *testing.T) {
	if !passesGate(t, &accessGate{}, "/api/v1/namespaces/org-old/pods", time.Second) {
		t.Error("an unarmed gate held a request")
	}
}

func TestAccessGate_ACancelledRequestStopsWaiting(t *testing.T) {
	gate := &accessGate{}
	gate.arm()
	gate.expect([]string{"org-old"})
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, "/api/v1/namespaces/org-old/pods", nil).WithContext(ctx)
	done := make(chan error, 1)
	go func() {
		_, err := gate.wrap(roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, nil })).RoundTrip(req)
		done <- err
	}()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled request kept waiting")
	}
}

// 149 namespaces bound one after another outlasted the liveness probe on prod;
// the binds run side by side, up to a bound. The fake clientset serialises its
// calls, so the overlap is measured on the pool itself.
func TestBindAll_RunsBindsSideBySideUpToTheWorkerBound(t *testing.T) {
	names := make([]string, 200)
	for i := range names {
		names[i] = fmt.Sprintf("org-proj-%03d", i)
	}
	var mu sync.Mutex
	inFlight, peak := 0, 0
	enter := func(delta int) {
		mu.Lock()
		defer mu.Unlock()
		inFlight += delta
		peak = max(peak, inFlight)
	}
	bind := func(context.Context, string) error {
		enter(1)
		time.Sleep(5 * time.Millisecond)
		enter(-1)
		return nil
	}
	started := time.Now()
	failures := bindAll(context.Background(), names, bind, nil)
	if len(failures) != 0 {
		t.Fatalf("failures: %v", failures)
	}
	if peak < 2 || peak > backfillWorkers {
		t.Errorf("peak concurrency %d, want between 2 and %d", peak, backfillWorkers)
	}
	if took := time.Since(started); took > 800*time.Millisecond {
		t.Errorf("took %s; 200 binds of 5ms in %d workers should take about 125ms", took, backfillWorkers)
	}
}

// A namespace is opened as soon as it is bound, not when the whole fleet is.
func TestBindAll_OpensEachNamespaceAsItIsBound(t *testing.T) {
	gate := &accessGate{}
	gate.arm()
	gate.expect([]string{"fast", "slow"})
	hold := make(chan struct{})
	bind := func(_ context.Context, name string) error {
		if name == "slow" {
			<-hold
		}
		return nil
	}
	done := make(chan struct{})
	go func() { bindAll(context.Background(), []string{"fast", "slow"}, bind, gate); close(done) }()
	if !passesGate(t, gate, "/api/v1/namespaces/fast/pods", 2*time.Second) {
		t.Error("fast namespace stayed held while another was still binding")
	}
	if passesGate(t, gate, "/api/v1/namespaces/slow/pods", 50*time.Millisecond) {
		t.Error("slow namespace opened before it was bound")
	}
	close(hold)
	<-done
}

// The backfill binds with its own client, which has the larger API allowance:
// the shared client would make it crawl again.
func TestBackfillProjectAccess_BindsWithTheBackfillClient(t *testing.T) {
	shared, backfill := fake.NewSimpleClientset(), fake.NewSimpleClientset()
	allowAfter(backfill, 1)
	client := NewClientFromInterfaces(shared, nil).WithProjectAccess(testAccess)
	client.backfillClientset = backfill
	seedProjectNamespaces(t, shared, 3)

	if _, err := client.BackfillProjectAccess(context.Background()); err != nil {
		t.Fatalf("BackfillProjectAccess: %v", err)
	}
	onBackfill, _ := backfill.RbacV1().RoleBindings(metav1.NamespaceAll).List(context.Background(), metav1.ListOptions{})
	onShared, _ := shared.RbacV1().RoleBindings(metav1.NamespaceAll).List(context.Background(), metav1.ListOptions{})
	if len(onBackfill.Items) != 3 || len(onShared.Items) != 0 {
		t.Errorf("bound %d on the backfill client and %d on the shared one, want 3 and 0", len(onBackfill.Items), len(onShared.Items))
	}
}

var quickBackoff = Backoff{Initial: time.Millisecond, Max: 5 * time.Millisecond}

// failBindsOf fails the first n RoleBinding creates in namespace.
func failBindsOf(clientset *fake.Clientset, namespace string, n int) *int {
	attempts := 0
	clientset.PrependReactor("create", "rolebindings", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.GetNamespace() != namespace {
			return false, nil, nil
		}
		attempts++
		if attempts <= n {
			return true, nil, errors.New("the API server is busy")
		}
		return false, nil, nil
	})
	return &attempts
}

// One namespace that could not be bound at boot must not stay unbound until
// the next restart: until it is, the storage budget cannot read it and every
// reservation is refused.
func TestRetryProjectAccess_KeepsTryingUntilTheNamespaceIsBound(t *testing.T) {
	client, clientset, _ := newAccessClient(t, 1)
	seedProjectNamespaces(t, clientset, 2)
	attempts := failBindsOf(clientset, "org-proj-001", 3)

	remaining := client.RetryProjectAccess(context.Background(), []string{"org-proj-001"}, quickBackoff)
	if len(remaining) != 0 {
		t.Fatalf("still failing: %v", remaining)
	}
	if *attempts != 4 {
		t.Errorf("attempts = %d, want 3 failures and then a success", *attempts)
	}
	if _, err := clientset.RbacV1().RoleBindings("org-proj-001").Get(context.Background(), ProjectRoleBindingName, metav1.GetOptions{}); err != nil {
		t.Errorf("namespace never bound: %v", err)
	}
}

func TestRetryProjectAccess_DropsNamespacesThatAreGoneOrForeign(t *testing.T) {
	client, clientset, _ := newAccessClient(t, 1)
	seedProjectNamespaces(t, clientset, 2)
	foreign := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: ProjectRoleBindingName, Namespace: "org-proj-001"},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "cluster-admin"},
	}
	if _, err := clientset.RbacV1().RoleBindings("org-proj-001").Create(context.Background(), foreign, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	done := make(chan []error, 1)
	go func() {
		done <- client.RetryProjectAccess(context.Background(), []string{"org-proj-001", "org-never-existed"}, quickBackoff)
	}()
	select {
	case remaining := <-done:
		if len(remaining) != 1 || !errors.Is(remaining[0], ErrForeignProjectBinding) {
			t.Errorf("remaining %v, want only the foreign binding reported", remaining)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("retry never gave up on a namespace that will not bind")
	}
}

func TestRetryProjectAccess_StopsWhenCancelled(t *testing.T) {
	client, clientset, _ := newAccessClient(t, 1)
	seedProjectNamespaces(t, clientset, 1)
	failBindsOf(clientset, "org-proj-000", 1<<30)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	remaining := client.RetryProjectAccess(ctx, []string{"org-proj-000"}, quickBackoff)
	if len(remaining) != 1 {
		t.Errorf("remaining %v, want the namespace still unbound", remaining)
	}
}

// failTimes fails the first n calls of verb on resource with a transient error.
func failTimes(clientset *fake.Clientset, verb, resource string, n int) *int {
	calls := 0
	clientset.PrependReactor(verb, resource, func(k8stesting.Action) (bool, runtime.Object, error) {
		calls++
		if calls <= n {
			return true, nil, errors.New("the API server is busy")
		}
		return false, nil, nil
	})
	return &calls
}

func boundIn(t *testing.T, clientset *fake.Clientset, namespace string) bool {
	t.Helper()
	_, err := clientset.RbacV1().RoleBindings(namespace).Get(context.Background(), ProjectRoleBindingName, metav1.GetOptions{})
	return err == nil
}

// A boot whose namespace list fails binds nothing, so the list itself must be
// retried: otherwise every namespace stays unbound until the next restart.
func TestBackfillProjectAccess_ReportsAFailedList(t *testing.T) {
	client, clientset, _ := newAccessClient(t, 1)
	failTimes(clientset, "list", "namespaces", 1)

	report, err := client.BackfillProjectAccess(context.Background())
	if err == nil || !report.ListFailed {
		t.Errorf("report %+v, err %v: want a failed list to be said so", report, err)
	}
}

func TestBackfillProjectAccess_AConfigErrorIsNotAFailedList(t *testing.T) {
	client := NewClientFromInterfaces(fake.NewSimpleClientset(), nil)

	report, err := client.BackfillProjectAccess(context.Background())
	if err == nil || report.ListFailed {
		t.Errorf("report %+v, err %v: a missing config must not be retried", report, err)
	}
}

func TestRetryListProjectNamespaces_KeepsTryingUntilTheListWorks(t *testing.T) {
	client, clientset, _ := newAccessClient(t, 1)
	seedProjectNamespaces(t, clientset, 2)
	calls := failTimes(clientset, "list", "namespaces", 3)

	names, err := client.RetryListProjectNamespaces(context.Background(), quickBackoff)
	if err != nil || len(names) != 2 || *calls != 4 {
		t.Errorf("names %v, err %v after %d list calls, want both namespaces after 3 failures", names, err, *calls)
	}
}

func TestRetryListProjectNamespaces_StopsWhenCancelled(t *testing.T) {
	client, clientset, _ := newAccessClient(t, 1)
	failTimes(clientset, "list", "namespaces", 1<<30)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	if _, err := client.RetryListProjectNamespaces(ctx, quickBackoff); err == nil {
		t.Error("a list that never works must end in an error when the context ends")
	}
}

// A namespace the retry is told about may meanwhile be terminating: binding in
// it would only fail, so it is dropped unbound.
func TestRetryProjectAccess_DropsATerminatingNamespaceUnbound(t *testing.T) {
	client, clientset, _ := newAccessClient(t, 1)
	ns := namespaceWithLabels("org-proj-dying", projectLabels())
	now := metav1.Now()
	ns.DeletionTimestamp = &now
	if _, err := clientset.CoreV1().Namespaces().Create(context.Background(), ns, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	remaining := client.RetryProjectAccess(context.Background(), []string{"org-proj-dying"}, quickBackoff)
	if len(remaining) != 0 || boundIn(t, clientset, "org-proj-dying") {
		t.Errorf("remaining %v, bound %v: a terminating namespace must be dropped, not bound", remaining, boundIn(t, clientset, "org-proj-dying"))
	}
}

// A namespace that cannot be read is retried, not dropped: reading it again
// later may work, and dropping it would leave it unbound for good.
func TestRetryProjectAccess_RetriesANamespaceItCannotRead(t *testing.T) {
	client, clientset, _ := newAccessClient(t, 1)
	seedProjectNamespaces(t, clientset, 1)
	reads := failTimes(clientset, "get", "namespaces", 2)

	remaining := client.RetryProjectAccess(context.Background(), []string{"org-proj-000"}, quickBackoff)
	if len(remaining) != 0 || !boundIn(t, clientset, "org-proj-000") || *reads < 3 {
		t.Errorf("remaining %v, bound %v after %d reads: want it bound once the read worked", remaining, boundIn(t, clientset, "org-proj-000"), *reads)
	}
}

// The retry takes its list from the caller, so it checks again that what it
// binds in is a project namespace.
func TestRetryProjectAccess_NeverBindsInAnotherKindOfNamespace(t *testing.T) {
	client, clientset, _ := newAccessClient(t, 1)
	other := namespaceWithLabels("kube-system", map[string]string{"excalibase.io/type": "platform"})
	if _, err := clientset.CoreV1().Namespaces().Create(context.Background(), other, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	remaining := client.RetryProjectAccess(context.Background(), []string{"kube-system"}, quickBackoff)
	if len(remaining) != 0 || boundIn(t, clientset, "kube-system") {
		t.Errorf("remaining %v, bound %v: a namespace that is not a project's must never be bound", remaining, boundIn(t, clientset, "kube-system"))
	}
}

// What cannot be bound must be visible: each round reports the namespaces
// still failing and why, so a permanent RBAC fault is not silent.
func TestRetryProjectAccess_ReportsWhatStillFailsEachRound(t *testing.T) {
	client, clientset, _ := newAccessClient(t, 1)
	seedProjectNamespaces(t, clientset, 1)
	failBindsOf(clientset, "org-proj-000", 2)
	type round struct {
		number int
		failed map[string]error
	}
	var rounds []round
	backoff := quickBackoff
	backoff.OnRound = func(number int, failed map[string]error) { rounds = append(rounds, round{number, failed}) }

	client.RetryProjectAccess(context.Background(), []string{"org-proj-000"}, backoff)

	if len(rounds) != 2 || rounds[0].number != 1 || rounds[1].number != 2 {
		t.Fatalf("rounds %+v, want the two failing rounds numbered 1 and 2", rounds)
	}
	if err := rounds[1].failed["org-proj-000"]; err == nil {
		t.Errorf("round 2 named %v, want the namespace's own error", rounds[1].failed)
	}
}

// RetryProjectAccess binds with the backfill's own client, like the backfill:
// the shared client's allowance would make it crawl.
func TestRetryProjectAccess_BindsWithTheBackfillClient(t *testing.T) {
	shared, backfill := fake.NewSimpleClientset(), fake.NewSimpleClientset()
	allowAfter(backfill, 1)
	client := NewClientFromInterfaces(shared, nil).WithProjectAccess(testAccess)
	client.backfillClientset = backfill
	client.accessPoll, client.accessTimeout = time.Millisecond, 50*time.Millisecond
	seedProjectNamespaces(t, shared, 2)
	seedProjectNamespaces(t, backfill, 2)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	client.RetryProjectAccess(ctx, []string{"org-proj-000", "org-proj-001"}, quickBackoff)

	onBackfill, _ := backfill.RbacV1().RoleBindings(metav1.NamespaceAll).List(context.Background(), metav1.ListOptions{})
	onShared, _ := shared.RbacV1().RoleBindings(metav1.NamespaceAll).List(context.Background(), metav1.ListOptions{})
	if len(onBackfill.Items) != 2 || len(onShared.Items) != 0 {
		t.Errorf("bound %d on the backfill client and %d on the shared one, want 2 and 0", len(onBackfill.Items), len(onShared.Items))
	}
}

func TestNextWait_DoublesUpToTheCeiling(t *testing.T) {
	cases := []struct{ wait, ceiling, want time.Duration }{
		{5 * time.Second, 2 * time.Minute, 10 * time.Second},
		{time.Minute, 2 * time.Minute, 2 * time.Minute},
		{90 * time.Second, 2 * time.Minute, 2 * time.Minute},
		{2 * time.Minute, 2 * time.Minute, 2 * time.Minute},
	}
	for _, c := range cases {
		if got := nextWait(c.wait, c.ceiling); got != c.want {
			t.Errorf("nextWait(%v, %v) = %v, want %v", c.wait, c.ceiling, got, c.want)
		}
	}
}
