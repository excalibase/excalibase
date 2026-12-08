package main

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"strings"
	"testing"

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
