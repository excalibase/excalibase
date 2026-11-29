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
	// retried is what the retry was asked to bind.
	retried   []string
	retryDone chan struct{}
}

func newBlockingBinder() *blockingBinder {
	return &blockingBinder{started: make(chan struct{}), release: make(chan struct{}), report: k8s.BackfillReport{Bound: 148, Failed: 1, FailedNamespaces: []string{"org-stuck"}}, retryDone: make(chan struct{})}
}

func (b *blockingBinder) ArmProjectAccessGate() { b.armed = true }

func (b *blockingBinder) RetryProjectAccess(_ context.Context, names []string, _ k8s.Backoff) []error {
	b.retried = names
	close(b.retryDone)
	return nil
}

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
	logged := make(chan string, 8)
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

	public, _ := listenersWithLoginLimit(t, 3)
	server := httptest.NewServer(public.Handler)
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
	select {
	case <-binder.retryDone:
		if len(binder.retried) != 1 || binder.retried[0] != "org-stuck" {
			t.Errorf("retried %v, want the namespace that failed", binder.retried)
		}
	case <-time.After(time.Second):
		t.Fatal("the namespace that failed to bind was never retried")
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
