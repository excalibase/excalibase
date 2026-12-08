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

func TestIAMMirrorReconcileFailureIsLoggedAndDoesNotPanic(t *testing.T) {
	out := captureLog(t)
	runIAMMirrorReconcile(context.Background(), &fakeMirrorReconciler{err: errors.New("db down")})
	if !strings.Contains(out.String(), "server keeps running") || !strings.Contains(out.String(), "db down") {
		t.Fatalf("failure not logged plainly: %q", out.String())
	}
}

func TestIAMMirrorReconcileLeftOverRowsWarnAndAreNeverOk(t *testing.T) {
	out := captureLog(t)
	left := fmt.Errorf("%w: 1 missing and 0 stale", pgstore.ErrIAMMirrorIncomplete)
	ok := testutil.ToFloat64(metrics.IAMMirrorReconcileOutcome(metrics.IAMMirrorOK))
	incomplete := testutil.ToFloat64(metrics.IAMMirrorReconcileOutcome(metrics.IAMMirrorIncomplete))
	runIAMMirrorReconcile(context.Background(), &fakeMirrorReconciler{drift: pgstore.IAMDrift{Missing: 2}, err: left})
	if !strings.Contains(out.String(), "WARN") || !strings.Contains(out.String(), "1 missing and 0 stale") {
		t.Fatalf("leftover rows not warned about: %q", out.String())
	}
	if got := testutil.ToFloat64(metrics.IAMMirrorReconcileOutcome(metrics.IAMMirrorOK)); got != ok {
		t.Fatalf("ok outcome moved from %v to %v", ok, got)
	}
	if got := testutil.ToFloat64(metrics.IAMMirrorReconcileOutcome(metrics.IAMMirrorIncomplete)); got != incomplete+1 {
		t.Fatalf("incomplete outcome = %v, want %v", got, incomplete+1)
	}
}

func TestIAMMirrorReconcileLogsTheDriftItFound(t *testing.T) {
	out := captureLog(t)
	runIAMMirrorReconcile(context.Background(), &fakeMirrorReconciler{drift: pgstore.IAMDrift{Missing: 3, Stale: 2}})
	if !strings.Contains(out.String(), "3 missing and 2 stale") {
		t.Fatalf("drift not logged: %q", out.String())
	}
}

func TestIAMMirrorReconcileStartsWithoutAStore(t *testing.T) {
	startIAMMirrorReconcile(nil)()
}

func TestIAMMirrorReconcileIsStartedAtBoot(t *testing.T) {
	body, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "startIAMMirrorReconcile(sqlStore)") {
		t.Fatal("main.go does not start the IAM mirror reconcile")
	}
}
