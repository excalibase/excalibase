package handler

import (
	"context"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// RuntimeHost is where a project's function runtime lives: its creation, the
// state of a rollout, the plan cap and the address calls reach it at. The
// handler decides when and for whom; the host decides how and where.
type RuntimeHost interface {
	// RequireSandbox fails with ErrSandboxUnavailable when the isolation the
	// runtime must run under is missing. It is cheap to call per request.
	RequireSandbox(ctx context.Context) error
	// Exists reports whether the project's runtime has been created.
	Exists(ctx context.Context, namespace string) (bool, error)
	// Ensure brings the runtime to the spec, creating it if need be.
	Ensure(ctx context.Context, namespace string, spec k8s.DenoRuntimeSpec) error
	// Rollout reports whether the runtime runs its current spec and is available.
	Rollout(ctx context.Context, namespace string) (k8s.DenoRolloutState, error)
	// Servable reports whether the pods taking calls already have all of spec that must be in force.
	Servable(ctx context.Context, namespace string, spec k8s.DenoRuntimeSpec) (bool, error)
	// ApplyCap brings a live runtime to the plan's egress cap and says whether it changed.
	ApplyCap(ctx context.Context, namespace string, bitsPerSecond int64) (bool, error)
	// URL is the address calls reach the project's runtime at.
	URL(namespace string) string
}

// SetRuntimeHost wires the place per-project runtimes live. A nil host leaves
// the handler on the legacy shared runtime.
func (h *FunctionHandler) SetRuntimeHost(host RuntimeHost, image, runtimeSecret string) {
	h.runtimeHost = host
	h.runtimeImage = image
	h.runtimeSecret = runtimeSecret
}

// host is the project runtime host in use: the one set, else the cluster's
// when a cluster client is wired, else none.
func (h *FunctionHandler) host() RuntimeHost {
	if h.runtimeHost != nil {
		return h.runtimeHost
	}
	if h.k8sClient == nil {
		return nil
	}
	return &kubeRuntimeHost{kube: h.k8sClient, class: h.runtimeClass, gate: h.sandbox, urlFn: h.runtimeURLFn}
}

// runtimeURL is the address of the project's runtime.
func (h *FunctionHandler) runtimeURL(namespace string) string {
	if host := h.host(); host != nil {
		return host.URL(namespace)
	}
	return ""
}

// kubeRuntimeHost keeps a project's runtime as a Deployment in its namespace.
type kubeRuntimeHost struct {
	kube  k8s.KubeClient
	class string
	gate  *sandboxGate
	urlFn func(namespace string) string
}

func (k *kubeRuntimeHost) RequireSandbox(ctx context.Context) error {
	if k.class == "" {
		return nil
	}
	return k.gate.check(ctx, k.kube, k.class)
}

func (k *kubeRuntimeHost) Exists(ctx context.Context, namespace string) (bool, error) {
	return k.kube.GetDeployment(ctx, namespace, "deno-runtime")
}

func (k *kubeRuntimeHost) Ensure(ctx context.Context, namespace string, spec k8s.DenoRuntimeSpec) error {
	return k.kube.EnsureDenoRuntime(ctx, namespace, spec)
}

func (k *kubeRuntimeHost) Rollout(ctx context.Context, namespace string) (k8s.DenoRolloutState, error) {
	return k.kube.DenoRuntimeRollout(ctx, namespace)
}

func (k *kubeRuntimeHost) Servable(ctx context.Context, namespace string, spec k8s.DenoRuntimeSpec) (bool, error) {
	return k.kube.DenoRuntimeServable(ctx, namespace, spec)
}

func (k *kubeRuntimeHost) ApplyCap(ctx context.Context, namespace string, bitsPerSecond int64) (bool, error) {
	return k.kube.ApplyFunctionRuntimeCap(ctx, namespace, bitsPerSecond)
}

func (k *kubeRuntimeHost) URL(namespace string) string {
	if k.urlFn != nil {
		return k.urlFn(namespace)
	}
	return fmt.Sprintf("http://deno-runtime.%s.svc.cluster.local:8000", namespace)
}
