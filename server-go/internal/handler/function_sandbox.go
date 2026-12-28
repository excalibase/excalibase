package handler

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// ErrSandboxUnavailable means the cluster cannot offer the gVisor RuntimeClass
// tenant functions must run under: it is missing, unreadable, or its handler
// is not runsc. Functions fail with it; the control plane keeps running.
var ErrSandboxUnavailable = errors.New("the function sandbox is not available")

const (
	msgSandboxUnavailable = "edge functions are unavailable: the gVisor sandbox is not available on this cluster"
	sandboxCheckTTL       = 30 * time.Second
)

// sandboxGate checks the sandbox class at most once per ttl, so a request does
// not cost a cluster read and a restored class is noticed without a restart.
type sandboxGate struct {
	mu      sync.Mutex
	ttl     time.Duration
	checked time.Time
	err     error
}

func (g *sandboxGate) check(ctx context.Context, kube k8s.KubeClient, class string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.checked.IsZero() && time.Since(g.checked) < g.ttl {
		return g.err
	}
	g.err = readSandbox(ctx, kube, class)
	g.checked = time.Now()
	if g.err != nil {
		log.Printf("ERROR: %v", g.err)
	}
	return g.err
}

// expire makes the next check read the cluster again.
func (g *sandboxGate) expire() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.checked = time.Time{}
}

func readSandbox(ctx context.Context, kube k8s.KubeClient, class string) error {
	found, err := kube.RuntimeClassExists(ctx, class)
	if err != nil {
		return fmt.Errorf("%w: RuntimeClass %q cannot be read: %v", ErrSandboxUnavailable, class, err)
	}
	if !found {
		return fmt.Errorf("%w: RuntimeClass %q does not exist", ErrSandboxUnavailable, class)
	}
	placement, err := kube.RuntimeClassPlacement(ctx, class)
	if err != nil {
		return fmt.Errorf("%w: RuntimeClass %q cannot be read: %v", ErrSandboxUnavailable, class, err)
	}
	if !k8s.IsGVisorHandler(placement.Handler) {
		return fmt.Errorf("%w: RuntimeClass %q has handler %q, want runsc", ErrSandboxUnavailable, class, placement.Handler)
	}
	return nil
}

// requireSandbox is the gate for every per-project runtime use. It is off until
// a sandbox class is named, which production always does.
func (h *FunctionHandler) requireSandbox(ctx context.Context) error {
	host := h.host()
	if host == nil {
		return nil
	}
	return host.RequireSandbox(ctx)
}

// ensureRuntime brings the project's runtime to its wanted spec, sandbox class
// included, and waits for any pod it replaces.
func (h *FunctionHandler) ensureRuntime(ctx context.Context, projectID, namespace string, budget time.Duration) error {
	if err := h.applyRuntime(ctx, projectID, namespace); err != nil {
		return err
	}
	return h.waitForRollout(ctx, namespace, budget)
}

// applyRuntime brings the runtime's spec up to date without waiting for its pods.
func (h *FunctionHandler) applyRuntime(ctx context.Context, projectID, namespace string) error {
	if err := h.requireSandbox(ctx); err != nil {
		return err
	}
	if err := h.refuseNewRuntime(ctx, projectID, namespace); err != nil {
		return err
	}
	if err := h.host().Ensure(ctx, namespace, h.liveRuntimeSpec(projectID)); err != nil {
		return fmt.Errorf("ensure deno runtime: %w", err)
	}
	return nil
}

// refuseNewRuntime stops a runtime from being created for an owner who is not
// verified (EXC-899). A runtime that already exists is not touched here. When
// the check or the lookup cannot be read, nothing is created.
func (h *FunctionHandler) refuseNewRuntime(ctx context.Context, projectID, namespace string) error {
	refusal := h.containerGate.CheckProject(ctx, projectID)
	if refusal == nil {
		return nil
	}
	exists, err := h.host().Exists(ctx, namespace)
	if err == nil && exists {
		return nil
	}
	return refusal
}

// OldCopiesGone is longer than an update keeps a copy of the previous release beside this one.
const OldCopiesGone = 15 * time.Minute

// ReconcileRuntimesAtStart reconciles now and once more after again: during an update a copy of the previous
// release may still write a runtime's old fence over the new one, and nothing else would put it back (EXC-1318).
func (h *FunctionHandler) ReconcileRuntimesAtStart(ctx context.Context, again time.Duration) {
	h.ReconcileRuntimes(ctx)
	select {
	case <-ctx.Done():
	case <-time.After(again):
		h.ReconcileRuntimes(ctx)
	}
}

// ReconcileRuntimes brings every existing function runtime to its wanted spec
// at startup, so a runtime made before the sandbox class was required does not
// stay outside it until its next cold invoke. Projects without a runtime get
// none; failures are logged and the next replay or invoke retries.
func (h *FunctionHandler) ReconcileRuntimes(ctx context.Context) {
	lister, ok := h.store.(edgefn.ProjectLister)
	host := h.host()
	if !ok || host == nil {
		return
	}
	projects, err := lister.ProjectIDs()
	if err != nil {
		log.Printf("WARN: reconcile function runtimes: list projects: %v", err)
		return
	}
	if err := h.requireSandbox(ctx); err != nil {
		return
	}
	for _, projectID := range projects {
		namespace := h.namespaceFor(projectID)
		if namespace == "" {
			continue
		}
		// Ensuring a stopped runtime starts it again: not for a project that
		// is going away, nor one whose owner is suspended.
		if _, err := h.instanceFor(projectID); err != nil {
			continue
		}
		if err := h.orgGuard.CheckServingFresh(ctx, projectID); err != nil {
			continue
		}
		exists, err := host.Exists(ctx, namespace)
		if err != nil || !exists {
			continue
		}
		if err := host.Ensure(ctx, namespace, h.liveRuntimeSpec(projectID)); err != nil {
			log.Printf("WARN: reconcile function runtime %s: %v", projectID, err)
		}
		h.watchRollout(projectID, namespace)
	}
}
