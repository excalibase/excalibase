package service

import (
	"context"
	"testing"
)

// EXC-660: turning the setting off takes the running preview's reach to the database now, through the runtime.

func TestWithdrawPreviewDatabase_AsksTheRuntimeToTakeTheReachNow(t *testing.T) {
	app := sampleDeployApp()
	svc, _, kube := newDeployTestService(t, app)
	if err := svc.WithdrawPreviewDatabase(context.Background(), app.ProjectID, app); err != nil {
		t.Fatal(err)
	}
	if !callsContain(kube.Calls, "WithdrawPreviewDatabase:") {
		t.Fatalf("calls %v", kube.Calls)
	}
}

func TestWithdrawPreviewDatabase_AProjectWithNoNamespaceIsTold(t *testing.T) {
	app := sampleDeployApp()
	svc, _, kube := newDeployTestService(t, app)
	if err := svc.WithdrawPreviewDatabase(context.Background(), "no-such-project", app); err == nil {
		t.Fatal("a preview of a project with no namespace was reported as taken off")
	}
	if callsContain(kube.Calls, "WithdrawPreviewDatabase:") {
		t.Fatalf("the runtime was asked with no namespace: %v", kube.Calls)
	}
}

func callsContain(calls []string, prefix string) bool {
	for _, call := range calls {
		if len(call) >= len(prefix) && call[:len(prefix)] == prefix {
			return true
		}
	}
	return false
}
