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
		w.WriteHeader(http.StatusForbidden)
		writeJSON(w, map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Forbidden", "code": 403})
		return
	}
	w.WriteHeader(http.StatusCreated)
	writeJSON(w, map[string]any{"kind": "RoleBinding", "apiVersion": "rbac.authorization.k8s.io/v1", "metadata": map[string]any{"name": ProjectRoleBindingName, "namespace": namespace}})
}

func writeJSON(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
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
