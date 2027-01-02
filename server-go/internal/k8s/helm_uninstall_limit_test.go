package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/release"
	"helm.sh/helm/v3/pkg/storage"
	"helm.sh/helm/v3/pkg/storage/driver"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
)

const (
	partNS      = "tenant"
	partRelease = "watcher"
	partPath    = "/api/v1/namespaces/" + partNS + "/configmaps/part"
	secretsPath = "/api/v1/namespaces/" + partNS + "/secrets"
	// backInTime is far above every limit in these tests and far below Helm's own two minutes.
	backInTime = 15 * time.Second
)

// helmCluster is an API server that holds one installed release of one part.
type helmCluster struct {
	client  *Client
	secrets typedcorev1.SecretInterface

	mu sync.Mutex
	// stays keeps the part after it was told to go; silent is the "METHOD path" that is never answered.
	stays     bool
	silent    string
	standing  bool
	deletes   int
	requests  int
	onDelete  func()
	abandoned chan struct{}
	release   chan struct{}
}

func newHelmCluster(t *testing.T) *helmCluster {
	t.Helper()
	h := &helmCluster{
		client: &Client{}, secrets: fake.NewSimpleClientset().CoreV1().Secrets(partNS),
		standing: true, abandoned: make(chan struct{}, 8), release: make(chan struct{}),
	}
	err := storage.Init(driver.NewSecrets(h.secrets)).Create(&release.Release{
		Name: partRelease, Namespace: partNS, Version: 1, Info: &release.Info{Status: release.StatusDeployed},
		Chart:    &chart.Chart{Metadata: &chart.Metadata{Name: "part", Version: "1.0.0"}},
		Manifest: "---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: part\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(h)
	t.Cleanup(api.Close)
	t.Cleanup(func() { close(h.release) })
	dir := t.TempDir()
	kubeconfig := filepath.Join(dir, "config")
	content := fmt.Sprintf(`{"apiVersion":"v1","kind":"Config","current-context":"c",
"clusters":[{"name":"c","cluster":{"server":%q}}],"users":[{"name":"c","user":{}}],
"contexts":[{"name":"c","context":{"cluster":"c","user":"c"}}]}`, api.URL)
	if err := os.WriteFile(kubeconfig, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", kubeconfig)
	t.Setenv("KUBECACHEDIR", dir)
	return h
}

func (h *helmCluster) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	h.requests++
	silent := h.silent == r.Method+" "+r.URL.Path
	h.mu.Unlock()
	if silent {
		_, _ = io.Copy(io.Discard, r.Body) // only then does the server see the client go
		select {
		case <-r.Context().Done():
			h.abandoned <- struct{}{}
		case <-h.release:
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	code, answer := h.answer(r)
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(answer)
}

func (h *helmCluster) answer(r *http.Request) (int, any) {
	switch path := r.URL.Path; {
	case path == "/version":
		return http.StatusOK, map[string]string{"major": "1", "minor": "33", "gitVersion": "v1.33.0"}
	case path == "/api":
		return http.StatusOK, metav1.APIVersions{TypeMeta: metav1.TypeMeta{Kind: "APIVersions"}, Versions: []string{"v1"}}
	case path == "/apis":
		return http.StatusOK, metav1.APIGroupList{TypeMeta: metav1.TypeMeta{Kind: "APIGroupList", APIVersion: "v1"}}
	case path == "/api/v1":
		return http.StatusOK, metav1.APIResourceList{TypeMeta: metav1.TypeMeta{Kind: "APIResourceList"}, GroupVersion: "v1",
			APIResources: []metav1.APIResource{{Name: "configmaps", Namespaced: true, Kind: "ConfigMap", Verbs: metav1.Verbs{"get", "delete"}}}}
	case path == partPath:
		return h.part(r.Method)
	case strings.HasPrefix(path, secretsPath):
		return h.record(r)
	}
	return notFound()
}

func notFound() (int, any) {
	return http.StatusNotFound, metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
		Status: metav1.StatusFailure, Reason: metav1.StatusReasonNotFound, Code: http.StatusNotFound}
}

func (h *helmCluster) part(method string) (int, any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.standing {
		return notFound()
	}
	if method == http.MethodDelete {
		h.deletes++
		h.standing = h.stays
		if h.onDelete != nil {
			h.onDelete()
		}
	}
	return http.StatusOK, corev1.ConfigMap{TypeMeta: metav1.TypeMeta{Kind: "ConfigMap", APIVersion: "v1"},
		ObjectMeta: metav1.ObjectMeta{Name: "part", Namespace: partNS}}
}

func (h *helmCluster) record(r *http.Request) (int, any) {
	name := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, secretsPath), "/")
	var answer any
	var err error
	switch r.Method {
	case http.MethodGet:
		if name != "" {
			var secret *corev1.Secret
			if secret, err = h.secrets.Get(r.Context(), name, metav1.GetOptions{}); err == nil {
				secret.TypeMeta = metav1.TypeMeta{Kind: "Secret", APIVersion: "v1"}
			}
			answer = secret
			break
		}
		var list *corev1.SecretList
		if list, err = h.secrets.List(r.Context(), metav1.ListOptions{}); err == nil {
			list.TypeMeta = metav1.TypeMeta{Kind: "SecretList", APIVersion: "v1"}
		}
		answer = list
	case http.MethodPut:
		var secret corev1.Secret
		if err = json.NewDecoder(r.Body).Decode(&secret); err == nil {
			_, err = h.secrets.Update(r.Context(), &secret, metav1.UpdateOptions{})
		}
		secret.TypeMeta = metav1.TypeMeta{Kind: "Secret", APIVersion: "v1"}
		answer = secret
	case http.MethodDelete:
		err = h.secrets.Delete(r.Context(), name, metav1.DeleteOptions{})
		answer = metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: metav1.StatusSuccess}
	}
	if err != nil {
		return notFound()
	}
	return http.StatusOK, answer
}

func (h *helmCluster) set(change func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	change()
}

// remove removes the release and fails the test when no answer comes in time.
func (h *helmCluster) remove(ctx context.Context, t *testing.T) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- h.client.UninstallHelmChart(ctx, partNS, partRelease) }()
	select {
	case err := <-done:
		return err
	case <-time.After(backInTime):
		t.Fatalf("the removal did not come back within %s", backInTime)
		return nil
	}
}

func (h *helmCluster) wantLeft(t *testing.T, records int) {
	t.Helper()
	list, err := h.secrets.List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != records {
		t.Errorf("records of the release = %d, want %d", len(list.Items), records)
	}
}

func within(t *testing.T, limit time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	t.Cleanup(cancel)
	return ctx
}

func wantOutOfTime(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the time to be over", err)
	}
}

func TestUninstallHelmChart_APartThatGoesIsGoneWithItsRecord(t *testing.T) {
	h := newHelmCluster(t)
	for range 2 { // the second finds nothing and is content
		if err := h.remove(within(t, backInTime), t); err != nil {
			t.Fatal(err)
		}
		h.wantLeft(t, 0)
	}
	if h.standing {
		t.Error("the part still stands")
	}
}

func TestUninstallHelmChart_APartThatStaysEndsWithTheCallersTime(t *testing.T) {
	h := newHelmCluster(t)
	h.stays = true
	wantOutOfTime(t, h.remove(within(t, time.Second), t))
	if h.deletes != 1 {
		t.Errorf("the part was told to go %d times, want once", h.deletes)
	}
	// The next try must look again, not take the part for gone.
	h.wantLeft(t, 1)
	wantOutOfTime(t, h.remove(within(t, time.Second), t))

	h.set(func() { h.stays = false })
	if err := h.remove(within(t, backInTime), t); err != nil {
		t.Fatalf("once the part goes: %v", err)
	}
	h.wantLeft(t, 0)
}

// lateContext ends a moment after its deadline, as a context does when its timer runs late.
type lateContext struct {
	deadline time.Time
	done     chan struct{}
}

func (c lateContext) Deadline() (time.Time, bool) { return c.deadline, true }
func (c lateContext) Done() <-chan struct{}       { return c.done }
func (c lateContext) Value(any) any               { return nil }

func (c lateContext) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// Helm times its wait by itself, so it can give up before the caller's context has ended.
func TestUninstallHelmChart_ADeadlineThatHasPassedCountsBeforeItsTimerRan(t *testing.T) {
	h := newHelmCluster(t)
	h.stays = true
	late := lateContext{deadline: time.Now().Add(time.Second), done: make(chan struct{})}
	time.AfterFunc(1500*time.Millisecond, func() { close(late.done) })
	err := h.remove(late, t)
	h.wantLeft(t, 1)
	wantOutOfTime(t, err)
}

func TestUninstallHelmChart_ASilentClusterEndsWithTheSameTime(t *testing.T) {
	for name, c := range map[string]struct {
		silent string
		// ours is our own limit, for a caller that has none.
		ours time.Duration
	}{
		"from the start":                            {silent: "GET /version"},
		"asked for the record":                      {silent: "GET " + secretsPath},
		"asked what it knows":                       {silent: "GET /api/v1"},
		"told to remove the part":                   {silent: "DELETE " + partPath},
		"asked whether the part is gone":            {silent: "GET " + partPath},
		"asked that by a caller without a limit":    {silent: "GET " + partPath, ours: time.Second},
		"from the start, to a caller without limit": {silent: "GET /version", ours: time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHelmCluster(t)
			h.silent, h.client.helmRemoval = c.silent, c.ours
			ctx := context.Background()
			if c.ours == 0 {
				ctx = within(t, time.Second)
			}
			wantOutOfTime(t, h.remove(ctx, t))
			select {
			case <-h.abandoned:
			case <-time.After(backInTime):
				t.Fatal("the request is still open after the answer")
			}
			h.wantLeft(t, 1)

			h.set(func() { h.silent = "" })
			h.client.helmRemoval = 0
			if err := h.remove(within(t, backInTime), t); err != nil {
				t.Fatalf("once the cluster answers: %v", err)
			}
			h.wantLeft(t, 0)
		})
	}
}

func TestUninstallHelmChart_WithNoTimeLeftAsksNothing(t *testing.T) {
	h := newHelmCluster(t)
	wantOutOfTime(t, h.remove(within(t, -time.Second), t))
	if h.requests != 0 || !h.standing {
		t.Errorf("requests = %d, standing = %v; want the release untouched", h.requests, h.standing)
	}
	h.wantLeft(t, 1)
}

func TestUninstallHelmChart_StoppedHalfwayIsFinishedByTheNext(t *testing.T) {
	h := newHelmCluster(t)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	h.stays, h.onDelete = true, stop
	if err := h.remove(ctx, t); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the stop", err)
	}
	h.wantLeft(t, 1)
	h.set(func() { h.stays, h.onDelete = false, nil })
	if err := h.remove(within(t, backInTime), t); err != nil {
		t.Fatal(err)
	}
	h.wantLeft(t, 0)
}

func TestUninstallHelmChart_TwoAtOnceBothEndAndThePartGoes(t *testing.T) {
	h := newHelmCluster(t)
	done := make(chan error, 2)
	for range 2 {
		go func() { done <- h.client.UninstallHelmChart(context.Background(), partNS, partRelease) }()
	}
	for range 2 {
		select {
		case err := <-done: // the later one may find the record taken by the other
			t.Logf("answer: %v", err)
		case <-time.After(backInTime):
			t.Fatal("a removal did not come back")
		}
	}
	if err := h.remove(within(t, backInTime), t); err != nil {
		t.Fatal(err)
	}
	h.wantLeft(t, 0)
	if h.standing {
		t.Error("the part still stands")
	}
}

func TestHelmRemovalContext_IsTheSmallerOfTwoMinutesAndTheCallersTime(t *testing.T) {
	for name, c := range map[string]struct{ caller, want time.Duration }{
		"no limit":     {0, 2 * time.Minute},
		"less time":    {30 * time.Second, 30 * time.Second},
		"more time":    {8 * time.Minute, 2 * time.Minute},
		"time is over": {-time.Second, 0},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			if c.caller != 0 {
				ctx = within(t, c.caller)
			}
			ctx, cancel := (&Client{}).helmRemovalContext(ctx)
			defer cancel()
			deadline, ok := ctx.Deadline()
			if left := time.Until(deadline); !ok || left > c.want || left < c.want-5*time.Second {
				t.Errorf("time left = %s, want %s", left, c.want)
			}
		})
	}
}
