package main

import (
	"context"
	"errors"
	"fmt"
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
	// listRetried is whether the namespace list was asked for again, and listed what it answered.
	listRetried bool
	listed      []string
	// the backoffs the retries were given, to see that what still fails is reported.
	listBackoff, retryBackoff k8s.Backoff
	backfillErr               error
}

func newBlockingBinder() *blockingBinder {
	return &blockingBinder{started: make(chan struct{}), release: make(chan struct{}), report: k8s.BackfillReport{Bound: 148, Failed: 1, FailedNamespaces: []string{"org-stuck"}}, retryDone: make(chan struct{})}
}

func (b *blockingBinder) ArmProjectAccessGate() { b.armed = true }

func (b *blockingBinder) RetryListProjectNamespaces(_ context.Context, backoff k8s.Backoff) ([]string, error) {
	b.listRetried = true
	b.listBackoff = backoff
	return b.listed, nil
}

func (b *blockingBinder) RetryProjectAccess(_ context.Context, names []string, backoff k8s.Backoff) []error {
	b.retried = names
	b.retryBackoff = backoff
	close(b.retryDone)
	return nil
}

func (b *blockingBinder) BackfillProjectAccess(ctx context.Context) (k8s.BackfillReport, error) {
	close(b.started)
	select {
	case <-b.release:
	case <-ctx.Done():
	}
	return b.report, b.backfillErr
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

// A boot whose list failed binds nothing: the list is retried, and what it finds is retried too.
func TestStartProjectAccessBackfill_RetriesAFailedList(t *testing.T) {
	binder := newBlockingBinder()
	binder.report = k8s.BackfillReport{ListFailed: true}
	binder.backfillErr = errors.New("list project namespaces: the API server is busy")
	binder.listed = []string{"org-a", "org-b"}
	close(binder.release)

	startProjectAccessBackfill(binder, "excalibase-provisioning-project", func(string, ...any) {})

	select {
	case <-binder.retryDone:
	case <-time.After(time.Second):
		t.Fatal("the namespaces a failed list left unbound were never retried")
	}
	if !binder.listRetried || len(binder.retried) != 2 {
		t.Errorf("list retried %v, namespaces retried %v, want the list asked again and both namespaces bound", binder.listRetried, binder.retried)
	}
}

// A config error cannot be fixed by waiting, so it is logged and nothing is retried.
func TestStartProjectAccessBackfill_DoesNotRetryAConfigError(t *testing.T) {
	binder := newBlockingBinder()
	binder.report = k8s.BackfillReport{}
	binder.backfillErr = errors.New("project access: no cluster role")
	close(binder.release)

	startProjectAccessBackfill(binder, "excalibase-provisioning-project", func(string, ...any) {})

	select {
	case <-binder.retryDone:
		t.Fatal("a config error was retried")
	case <-time.After(100 * time.Millisecond):
	}
	if binder.listRetried {
		t.Error("the list was retried for a config error")
	}
}

// The retry runs for as long as the process does, so what keeps failing is logged
// on the first round and then now and then, not every round.
func TestLogRetryRound_LogsTheFirstRoundAndEveryTenth(t *testing.T) {
	var lines []string
	logRound := logRetryRound(func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) })
	failed := map[string]error{"org-b": errors.New("forbidden"), "org-a": errors.New("busy")}

	for round := 1; round <= 21; round++ {
		logRound(round, failed)
	}

	if len(lines) != 3 {
		t.Fatalf("%d rounds logged, want rounds 1, 11 and 21: %v", len(lines), lines)
	}
	for _, want := range []string{"org-a", "busy", "org-b", "forbidden"} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("round 1 line %q does not name %q", lines[0], want)
		}
	}
}

// Each retry reports what still fails through the backoff it is given: without that a fault
// that never clears retries in silence.
func TestRetryProjectAccess_ReportsStillFailingNamespacesThroughTheBackoff(t *testing.T) {
	binder := newBlockingBinder()
	binder.report = k8s.BackfillReport{ListFailed: true}
	binder.backfillErr = errors.New("list project namespaces: busy")
	binder.listed = []string{"org-a"}
	close(binder.release)
	logged := make(chan string, 32)
	startProjectAccessBackfill(binder, "excalibase-provisioning-project", func(format string, args ...any) { logged <- fmt.Sprintf(format, args...) })
	select {
	case <-binder.retryDone:
	case <-time.After(time.Second):
		t.Fatal("never retried")
	}

	for name, backoff := range map[string]k8s.Backoff{"the list retry": binder.listBackoff, "the bind retry": binder.retryBackoff} {
		if backoff.OnRound == nil {
			t.Fatalf("%s was given no way to report what still fails", name)
		}
	}
	binder.retryBackoff.OnRound(1, map[string]error{"org-a": errors.New("forbidden")})
	deadline := time.After(time.Second)
	for {
		select {
		case line := <-logged:
			if strings.Contains(line, "forbidden") {
				return
			}
		case <-deadline:
			t.Fatal("the round was not logged with its error")
		}
	}
}
