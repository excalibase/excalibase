package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/dockerapps"
	"github.com/excalibase/provisioning-poc/internal/features"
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

func TestFunctionHostIsWiredOnlyWhenTheFlagIsOn(t *testing.T) {
	single := config.AppConfig{ProvisionerMode: "docker"}
	if host, err := functionRuntimeHostFor(single, nil); host != nil || err != nil {
		t.Fatalf("flag off: host %v err %v, want neither", host, err)
	}
	dark := []features.Feature{features.FunctionRuntimeDocker}
	on := config.AppConfig{ProvisionerMode: "docker", DenoRuntimeImage: pinnedRuntimeImage, DenoRuntimeSecret: "s", DarkFeatures: dark}
	if _, err := functionRuntimeHostFor(on, nil); err == nil || !strings.Contains(err.Error(), "app hosting") {
		t.Fatal("flag on without app hosting must refuse to start: there is no engine to run the runtime on")
	}
	noSecret := config.AppConfig{ProvisionerMode: "docker", DenoRuntimeImage: pinnedRuntimeImage, DarkFeatures: dark}
	if _, err := functionRuntimeHostFor(noSecret, nil); err == nil || !strings.Contains(err.Error(), "DENO_RUNTIME_SECRET") {
		t.Fatal("a runtime with no shared secret answers anyone who can reach it; refuse to start")
	}
	unpinned := config.AppConfig{ProvisionerMode: "docker", DenoRuntimeImage: "excalibase/deno-runtime:latest", DenoRuntimeSecret: "s", DarkFeatures: dark}
	if _, err := functionRuntimeHostFor(unpinned, nil); err == nil || !strings.Contains(err.Error(), "DENO_RUNTIME_IMAGE") {
		t.Fatalf("a moving tag must stop the server: %v", err)
	}
	cluster := config.AppConfig{ProvisionerMode: "k8s", DarkFeatures: dark}
	if host, err := functionRuntimeHostFor(cluster, nil); host != nil || err != nil {
		t.Fatalf("the flag means nothing on a cluster: host %v err %v", host, err)
	}
}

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
