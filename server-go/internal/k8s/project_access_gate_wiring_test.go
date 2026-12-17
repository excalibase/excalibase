package k8s

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// fakeAPI is a Kubernetes API server for the gate's wiring: the real client,
// transport and gate talk to it over HTTP, so what is tested is what boot runs.
type fakeAPI struct {
	namespaces []string
	listFails  bool
	// bindFails and bindHeld name namespaces whose RoleBinding create fails or
	// waits for release.
	bindFails map[string]bool
	bindHeld  map[string]chan struct{}
	mu        sync.Mutex
	started   map[string]chan struct{}
}

func newFakeAPI(namespaces ...string) *fakeAPI {
	api := &fakeAPI{namespaces: namespaces, bindFails: map[string]bool{}, bindHeld: map[string]chan struct{}{}, started: map[string]chan struct{}{}}
	for _, ns := range namespaces {
		api.started[ns] = make(chan struct{})
	}
	return api
}

func (a *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && path == "/api/v1/namespaces":
		if a.listFails {
			http.Error(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","code":500}`, http.StatusInternalServerError)
			return
		}
		items := []map[string]any{}
		for _, ns := range a.namespaces {
			items = append(items, map[string]any{"metadata": map[string]any{"name": ns}})
		}
		writeJSON(w, map[string]any{"kind": "NamespaceList", "apiVersion": "v1", "items": items})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/api/v1/namespaces/") && strings.Count(path, "/") == 4:
		writeJSON(w, map[string]any{"kind": "Namespace", "apiVersion": "v1", "metadata": map[string]any{"name": strings.TrimPrefix(path, "/api/v1/namespaces/")}})
	case r.Method == http.MethodGet && (strings.Contains(path, "/rolebindings/") || strings.Contains(path, "/networkpolicies/")):
		writeJSONStatus(w, http.StatusNotFound, map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404})
	case strings.HasSuffix(path, "/rolebindings") && r.Method == http.MethodPost:
		a.bind(w, r, strings.Split(path, "/")[5])
	case strings.HasSuffix(path, "/selfsubjectaccessreviews"):
		writeJSON(w, map[string]any{"kind": "SelfSubjectAccessReview", "apiVersion": "authorization.k8s.io/v1", "status": map[string]any{"allowed": true}})
	case strings.HasSuffix(path, "/pods"):
		writeJSON(w, map[string]any{"kind": "PodList", "apiVersion": "v1", "items": []any{}})
	default:
		http.NotFound(w, r)
	}
}

func (a *fakeAPI) bind(w http.ResponseWriter, r *http.Request, namespace string) {
	a.mu.Lock()
	held, fails, started := a.bindHeld[namespace], a.bindFails[namespace], a.started[namespace]
	a.mu.Unlock()
	if started != nil {
		close(started)
	}
	if held != nil {
		select {
		case <-held:
		case <-r.Context().Done():
		}
	}
	if fails {
		writeJSONStatus(w, http.StatusForbidden, map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Forbidden", "code": 403})
		return
	}
	writeJSONStatus(w, http.StatusCreated, map[string]any{"kind": "RoleBinding", "apiVersion": "rbac.authorization.k8s.io/v1", "metadata": map[string]any{"name": ProjectRoleBindingName, "namespace": namespace}})
}

func writeJSON(w http.ResponseWriter, body any) { writeJSONStatus(w, http.StatusOK, body) }

func writeJSONStatus(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func clientOver(t *testing.T, api http.Handler, access ProjectAccess) *Client {
	t.Helper()
	server := httptest.NewServer(api)
	t.Cleanup(server.Close)
	client, err := NewClientWith(ClientOptions{APIURL: server.URL, BearerToken: "token"})
	if err != nil {
		t.Fatal(err)
	}
	return client.WithProjectAccess(access)
}

// reaches reports whether a request into namespace goes out within a second.
func reaches(client *Client, namespace string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := client.clientset.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{})
	return err == nil
}

// A backfill that stops early must not leave requests waiting for a binding
// that is never coming.
func TestBackfillGate_OpensWhenTheNamespaceListFails(t *testing.T) {
	api := newFakeAPI("org-a")
	api.listFails = true
	client := clientOver(t, api, testAccess)
	client.ArmProjectAccessGate()
	if _, err := client.BackfillProjectAccess(context.Background()); err == nil {
		t.Fatal("want the failed list reported")
	}
	if !reaches(client, "org-a") {
		t.Error("requests still wait after the backfill gave up")
	}
}

func TestBackfillGate_OpensWhenAccessIsNotConfigured(t *testing.T) {
	client := clientOver(t, newFakeAPI("org-a"), ProjectAccess{})
	client.ArmProjectAccessGate()
	if _, err := client.BackfillProjectAccess(context.Background()); err == nil {
		t.Fatal("want ErrProjectAccessUnset")
	}
	if !reaches(client, "org-a") {
		t.Error("requests still wait after the backfill refused to start")
	}
}

// Until the namespace list is known every namespaced request waits; once it is,
// a namespace that is not bound yet waits and one that is bound goes through.
func TestBackfillGate_HoldsOnlyTheNamespacesStillToBind(t *testing.T) {
	api := newFakeAPI("org-slow", "org-fast")
	api.bindHeld["org-slow"] = make(chan struct{})
	client := clientOver(t, api, testAccess)
	client.ArmProjectAccessGate()
	if reaches(client, "org-slow") {
		t.Fatal("a request went out before the backfill had listed the namespaces")
	}
	done := make(chan struct{})
	go func() { _, _ = client.BackfillProjectAccess(context.Background()); close(done) }()
	<-api.started["org-slow"]
	if !reaches(client, "org-fast") {
		t.Error("a bound namespace was held while another was still binding")
	}
	if reaches(client, "org-slow") {
		t.Error("a request into a namespace still being bound went out")
	}
	close(api.bindHeld["org-slow"])
	<-done
	if !reaches(client, "org-slow") {
		t.Error("requests still wait after the backfill finished")
	}
}

// A namespace whose bind failed is opened at once, not when the rest are done:
// the call then fails with the API's own answer instead of hanging.
func TestBackfillGate_OpensANamespaceWhoseBindFailed(t *testing.T) {
	api := newFakeAPI("org-bad", "org-slow")
	api.bindFails["org-bad"] = true
	api.bindHeld["org-slow"] = make(chan struct{})
	client := clientOver(t, api, testAccess)
	client.ArmProjectAccessGate()
	done := make(chan struct{})
	go func() { _, _ = client.BackfillProjectAccess(context.Background()); close(done) }()
	<-api.started["org-slow"]
	if !reaches(client, "org-bad") {
		t.Error("a namespace that could not be bound stayed held")
	}
	close(api.bindHeld["org-slow"])
	<-done
}

// The zero gate is what a client built without one carries.
func TestAccessGate_ReleaseAllOnAnUnarmedGateIsHarmless(t *testing.T) {
	var unarmed accessGate
	unarmed.releaseAll()
	unarmed.expect([]string{"org-a"})
	var none *accessGate
	none.releaseAll()
}

// The whole platform shares one client; only the boot backfill, which makes
// hundreds of calls at once, gets the larger allowance.
func TestNewClientWith_GivesOnlyTheBackfillTheLargerAPIAllowance(t *testing.T) {
	client := clientOver(t, newFakeAPI(), testAccess)
	if client.restConfig.QPS != apiQPS || client.restConfig.Burst != apiBurst {
		t.Errorf("shared client allowed %v/%d, want %v/%d", client.restConfig.QPS, client.restConfig.Burst, float32(apiQPS), apiBurst)
	}
	if client.backfillConfig == nil || client.backfillConfig.QPS != backfillQPS || client.backfillConfig.Burst != backfillBurst {
		t.Fatalf("backfill allowance %+v, want %v/%d", client.backfillConfig, float32(backfillQPS), backfillBurst)
	}
	if client.backfillClientset == nil {
		t.Error("no clientset for the backfill")
	}
}

// The backfill's own reads into a pending namespace (with the SSH bastion on it
// reads the namespace-isolation policy after binding) must not wait on the gate
// the backfill itself opens: that waited for its own context to expire (5 min)
// after every provisioning restart.
func TestBackfillGate_DoesNotHoldTheBackfillsOwnReads(t *testing.T) {
	client := clientOver(t, newFakeAPI("org-a", "org-b"), testAccess).WithSSHBastion(true)
	client.ArmProjectAccessGate()
	type result struct {
		report BackfillReport
		err    error
	}
	done := make(chan result, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go func() {
		report, err := client.BackfillProjectAccess(ctx)
		done <- result{report, err}
	}()
	select {
	case got := <-done:
		if got.err != nil || got.report.Bound != 2 {
			t.Fatalf("backfill bound %d, err %v; want 2 bound", got.report.Bound, got.err)
		}
		if got.report.Duration > 3*time.Second {
			t.Errorf("backfill took %v, it waited on its own gate", got.report.Duration)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("backfill still running after 5s: its own reads are held by the gate")
	}
}

// Control: the shared client (every other caller) is still held for a namespace
// that is pending, even though the backfill's client is not.
func TestBackfillGate_StillHoldsTheSharedClientsNetworkPolicyReads(t *testing.T) {
	api := newFakeAPI("org-slow")
	api.bindHeld["org-slow"] = make(chan struct{})
	client := clientOver(t, api, testAccess).WithSSHBastion(true)
	client.ArmProjectAccessGate()
	done := make(chan struct{})
	bctx, bcancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer bcancel()
	go func() { _, _ = client.BackfillProjectAccess(bctx); close(done) }()
	<-api.started["org-slow"]
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	_, err := client.clientset.NetworkingV1().NetworkPolicies("org-slow").Get(ctx, namespaceIsolationPolicy, metav1.GetOptions{})
	if err == nil || ctx.Err() == nil {
		t.Errorf("a request into a pending namespace went out (err %v)", err)
	}
	close(api.bindHeld["org-slow"])
	<-done
}

// BUG-1 as an operator sees it: provisioning has just restarted, its boot
// backfill is running with the SSH bastion on, and the platform's own loops
// (WAL archive monitor, metrics, certificate renewal) already read into the
// project namespaces through the shared client. Every one of those reads must
// be answered within seconds of the restart, not held until the backfill's
// 5-minute context expires.
func TestRestart_SharedClientReadsAreAnsweredWhileTheBackfillRuns(t *testing.T) {
	namespaces := []string{"org-a", "org-b", "org-c"}
	client := clientOver(t, newFakeAPI(namespaces...), testAccess).WithSSHBastion(true)
	client.ArmProjectAccessGate()
	backfillDone := make(chan error, 1)
	go func() {
		_, err := client.BackfillProjectAccess(context.Background())
		backfillDone <- err
	}()
	started := time.Now()
	for _, namespace := range namespaces {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := client.clientset.NetworkingV1().NetworkPolicies(namespace).Get(ctx, namespaceIsolationPolicy, metav1.GetOptions{})
		cancel()
		if err != nil && !apierrors.IsNotFound(err) {
			t.Fatalf("read into %s after %v: %v", namespace, time.Since(started), err)
		}
	}
	select {
	case err := <-backfillDone:
		if err != nil {
			t.Fatalf("backfill: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("backfill still running 5s after the restart")
	}
	if took := time.Since(started); took > 3*time.Second {
		t.Errorf("the restart took %v to answer the platform's own reads", took)
	}
}
