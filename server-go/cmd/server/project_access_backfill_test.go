package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// blockingBinder is a backfill that does not finish until released.
type blockingBinder struct {
	started chan struct{}
	release chan struct{}
	armed   bool
	report  k8s.BackfillReport
}

func newBlockingBinder() *blockingBinder {
	return &blockingBinder{started: make(chan struct{}), release: make(chan struct{}), report: k8s.BackfillReport{Bound: 149}}
}

func (b *blockingBinder) ArmProjectAccessGate() { b.armed = true }

func (b *blockingBinder) BackfillProjectAccess(ctx context.Context) (k8s.BackfillReport, error) {
	close(b.started)
	select {
	case <-b.release:
	case <-ctx.Done():
	}
	return b.report, nil
}

// The upgrade to 1.8.0 bound 149 namespaces before listening, outlasted the
// liveness probe and crash-looped the pod. Boot must not wait for the backfill.
func TestStartProjectAccessBackfill_DoesNotHoldUpTheServer(t *testing.T) {
	binder := newBlockingBinder()
	logged := make(chan string, 1)
	returned := make(chan struct{})
	go func() {
		startProjectAccessBackfill(binder, "excalibase-provisioning-project", func(format string, args ...any) { logged <- format })
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(time.Second):
		t.Fatal("startProjectAccessBackfill waited for the backfill")
	}
	if !binder.armed {
		t.Error("namespaces were not gated before the backfill began")
	}
	<-binder.started

	server := httptest.NewServer(healthzOnly())
	t.Cleanup(server.Close)
	resp, err := http.Get(server.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "ok" {
		t.Errorf("/healthz = %q while the backfill is still running", body)
	}

	close(binder.release)
	select {
	case line := <-logged:
		if !strings.Contains(line, "bound") {
			t.Errorf("summary %q does not say what was bound", line)
		}
	case <-time.After(time.Second):
		t.Fatal("no summary logged when the backfill finished")
	}
}

func TestStartProjectAccessBackfill_SkipsWithoutATenantRole(t *testing.T) {
	binder := newBlockingBinder()
	startProjectAccessBackfill(binder, "", func(string, ...any) {})
	select {
	case <-binder.started:
		t.Fatal("backfill ran without PROJECT_NAMESPACE_ROLE")
	case <-time.After(50 * time.Millisecond):
	}
	if binder.armed {
		t.Error("gate armed with nothing to wait for")
	}
}

func healthzOnly() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	return mux
}
