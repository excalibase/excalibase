package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/excalibase/provisioning-poc/internal/metrics"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

type fakeMirrorReconciler struct {
	drift pgstore.IAMDrift
	err   error
	calls int
}

func (f *fakeMirrorReconciler) ReconcileIAMMirror(context.Context) (pgstore.IAMDrift, error) {
	f.calls++
	return f.drift, f.err
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &out
}

// The policy gate answers every request and a member with no mirror row is refused, so a mirror
// that is not finished must stop the start instead of locking members out of a running server.
func TestIAMMirrorReconcileFailureStopsTheStart(t *testing.T) {
	out := captureLog(t)
	err := reconcileIAMMirrorBeforeServing(context.Background(), &fakeMirrorReconciler{err: errors.New("db down")})
	if err == nil || !strings.Contains(err.Error(), "db down") {
		t.Fatalf("a failed reconcile let the server start: %v", err)
	}
	if !strings.Contains(out.String(), "db down") {
		t.Fatalf("failure not logged plainly: %q", out.String())
	}
}

func TestIAMMirrorReconcileLeftOverRowsStopTheStartAndAreNeverOk(t *testing.T) {
	out := captureLog(t)
	left := fmt.Errorf("%w: 1 missing and 0 stale", pgstore.ErrIAMMirrorIncomplete)
	ok := testutil.ToFloat64(metrics.IAMMirrorReconcileOutcome(metrics.IAMMirrorOK))
	incomplete := testutil.ToFloat64(metrics.IAMMirrorReconcileOutcome(metrics.IAMMirrorIncomplete))
	err := reconcileIAMMirrorBeforeServing(context.Background(), &fakeMirrorReconciler{drift: pgstore.IAMDrift{Missing: 2}, err: left})
	if !errors.Is(err, pgstore.ErrIAMMirrorIncomplete) {
		t.Fatalf("leftover rows let the server start: %v", err)
	}
	if !strings.Contains(out.String(), "1 missing and 0 stale") {
		t.Fatalf("leftover rows not logged: %q", out.String())
	}
	if got := testutil.ToFloat64(metrics.IAMMirrorReconcileOutcome(metrics.IAMMirrorOK)); got != ok {
		t.Fatalf("ok outcome moved from %v to %v", ok, got)
	}
	if got := testutil.ToFloat64(metrics.IAMMirrorReconcileOutcome(metrics.IAMMirrorIncomplete)); got != incomplete+1 {
		t.Fatalf("incomplete outcome = %v, want %v", got, incomplete+1)
	}
}

func TestIAMMirrorReconcileSuccessLetsTheServerStart(t *testing.T) {
	rec := &fakeMirrorReconciler{}
	if err := reconcileIAMMirrorBeforeServing(context.Background(), rec); err != nil || rec.calls != 1 {
		t.Fatalf("a clean reconcile: err=%v calls=%d", err, rec.calls)
	}
}

func TestIAMMirrorReconcileLogsTheDriftItFound(t *testing.T) {
	out := captureLog(t)
	_ = reconcileIAMMirrorBeforeServing(context.Background(), &fakeMirrorReconciler{drift: pgstore.IAMDrift{Missing: 3, Stale: 2}})
	if !strings.Contains(out.String(), "3 missing and 2 stale") {
		t.Fatalf("drift not logged: %q", out.String())
	}
}

func TestIAMMirrorReconcileNeedsNoStore(t *testing.T) {
	if err := reconcileStoreIAMMirror(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
}

func TestIAMMirrorReconcileRunsBeforeServing(t *testing.T) {
	body, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "reconcileStoreIAMMirror(") {
		t.Fatal("main.go does not reconcile the IAM mirror before serving")
	}
}
