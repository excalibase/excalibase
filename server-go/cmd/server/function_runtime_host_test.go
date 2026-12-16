package main

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/dockerapps"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const pinnedRuntimeImage = "excalibase/deno-runtime@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

type stubFunctionBackend struct{ sandboxErr error }

func (s stubFunctionBackend) RequireSandbox(context.Context) error       { return s.sandboxErr }
func (stubFunctionBackend) Exists(context.Context, string) (bool, error) { return true, nil }
func (s stubFunctionBackend) Ensure(context.Context, string, k8s.DenoRuntimeSpec) error {
	return s.sandboxErr
}
func (stubFunctionBackend) Rollout(context.Context, string) (k8s.DenoRolloutState, error) {
	return k8s.DenoRuntimeReady, nil
}
func (stubFunctionBackend) ApplyCap(context.Context, string, int64) (bool, error) { return false, nil }
func (stubFunctionBackend) URL(string) string                                     { return "http://fn" }

func TestSingleHostFunctionHostReportsAMissingSandboxAsTheHandlersError(t *testing.T) {
	host := singleHostFunctionHost{inner: stubFunctionBackend{sandboxErr: dockerapps.ErrNoFunctionSandbox}}
	if err := host.RequireSandbox(context.Background()); !errors.Is(err, handler.ErrSandboxUnavailable) {
		t.Fatalf("RequireSandbox = %v, want the handler's ErrSandboxUnavailable so the route answers 503", err)
	}
	if err := host.Ensure(context.Background(), "ns", k8s.DenoRuntimeSpec{}); !errors.Is(err, handler.ErrSandboxUnavailable) {
		t.Fatalf("Ensure = %v, want the handler's ErrSandboxUnavailable", err)
	}
	host.inner = stubFunctionBackend{sandboxErr: errors.New("engine down")}
	if err := host.RequireSandbox(context.Background()); errors.Is(err, handler.ErrSandboxUnavailable) || err == nil {
		t.Fatalf("another failure must not read as a missing sandbox: %v", err)
	}
}
