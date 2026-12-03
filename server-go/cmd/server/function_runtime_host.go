package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/dockerapps"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/imageref"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// singleHostMode is PROVISIONER_MODE on a Docker or Podman host.
const singleHostMode = "docker"

// functionRuntimeBackend is what the single host offers the function handler.
type functionRuntimeBackend interface {
	RequireSandbox(ctx context.Context) error
	Exists(ctx context.Context, scope string) (bool, error)
	Ensure(ctx context.Context, scope string, spec k8s.DenoRuntimeSpec) error
	Rollout(ctx context.Context, scope string) (k8s.DenoRolloutState, error)
	ApplyCap(ctx context.Context, scope string, bitsPerSecond int64) (bool, error)
	URL(scope string) string
}

// singleHostFunctionHost lets the handler keep one error for a missing sandbox, whichever host it is on.
type singleHostFunctionHost struct{ inner functionRuntimeBackend }

var _ handler.RuntimeHost = singleHostFunctionHost{}

func (h singleHostFunctionHost) RequireSandbox(ctx context.Context) error {
	return asHandlerSandboxError(h.inner.RequireSandbox(ctx))
}

func (h singleHostFunctionHost) Ensure(ctx context.Context, scope string, spec k8s.DenoRuntimeSpec) error {
	return asHandlerSandboxError(h.inner.Ensure(ctx, scope, spec))
}

func (h singleHostFunctionHost) Exists(ctx context.Context, scope string) (bool, error) {
	return h.inner.Exists(ctx, scope)
}

func (h singleHostFunctionHost) Rollout(ctx context.Context, scope string) (k8s.DenoRolloutState, error) {
	return h.inner.Rollout(ctx, scope)
}

func (h singleHostFunctionHost) ApplyCap(ctx context.Context, scope string, bitsPerSecond int64) (bool, error) {
	return h.inner.ApplyCap(ctx, scope, bitsPerSecond)
}

func (h singleHostFunctionHost) URL(scope string) string { return h.inner.URL(scope) }

func asHandlerSandboxError(err error) error {
	if errors.Is(err, dockerapps.ErrNoFunctionSandbox) {
		return fmt.Errorf("%w; %v", handler.ErrSandboxUnavailable, err)
	}
	return err
}

// functionRuntimeHostFor is the single host's place for per-project function runtimes: none unless
// FEATURE_FUNCTIONRUNTIMEDOCKER is on, and then it needs app hosting's engine, gVisor and a pinned image.
func functionRuntimeHostFor(cfg config.AppConfig, apps *dockerapps.Runtime) (handler.RuntimeHost, error) {
	if cfg.ProvisionerMode != singleHostMode || !slices.Contains(cfg.DarkFeatures, features.FunctionRuntimeDocker) {
		return nil, nil
	}
	if cfg.DenoRuntimeSecret == "" {
		return nil, errors.New("DENO_RUNTIME_SECRET is not set: a runtime with no secret answers anyone who can reach it")
	}
	if err := imageref.RequirePinned(cfg.DenoRuntimeImage); err != nil {
		return nil, fmt.Errorf("DENO_RUNTIME_IMAGE: %w", err)
	}
	if apps == nil {
		return nil, errors.New("FEATURE_FUNCTIONRUNTIMEDOCKER needs app hosting (APP_HOSTING): the runtimes run on its engine")
	}
	runtime, err := dockerapps.NewFunctionRuntime(apps, dockerapps.FunctionRuntimeOptions{
		Sandbox: cfg.SingleHostApps.SandboxRuntime, Provisioning: cfg.FunctionCallerContainer,
	})
	if err != nil {
		return nil, err
	}
	return singleHostFunctionHost{inner: runtime}, nil
}

// wireSingleHostFunctionRuntime gives the function handler its runtime host on a single host, or
// stops the server when the operator turned the flag on without what it needs.
func wireSingleHostFunctionRuntime(cfg config.AppConfig, fnHandler *handler.FunctionHandler, apps *dockerapps.Runtime) {
	host, err := functionRuntimeHostFor(cfg, apps)
	if err != nil {
		log.Fatalf("function runtimes on a single host: %v", err)
	}
	if host == nil {
		return
	}
	fnHandler.SetRuntimeHost(host, cfg.DenoRuntimeImage, cfg.DenoRuntimeSecret)
	fnHandler.SetRuntimeProvisioningURL(cfg.DenoProvisioningURL)
	log.Printf("Edge functions: each project's runtime runs as a %s container on this host", cfg.SingleHostApps.SandboxRuntime)
}
