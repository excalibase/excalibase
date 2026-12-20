package main

import (
	"os"
	"strings"
	"testing"
)

// Bug 65: a create whose process died is looked for by every pod, not only at start.
func TestStartRecoveryRunsTheCreateRecoveryOnEveryPod(t *testing.T) {
	body, err := os.ReadFile("recovery.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "go provSvc.RunCreateRecovery(ctx, createRecoveryEvery)") {
		t.Fatal("startRecovery does not start the create recovery")
	}
	if createRecoveryEvery > 2*60*1e9 {
		t.Fatalf("a create whose process died waits %s to be noticed", createRecoveryEvery)
	}
}
