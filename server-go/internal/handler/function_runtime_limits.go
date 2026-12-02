package handler

import (
	"context"
	"log"
	"time"
)

// runtimeLimitPause is the wait after a runtime whose cap changed: its pod rolls, so one at a time.
const runtimeLimitPause = 5 * time.Second

// EnforceRuntimeLimits brings every live per-project function runtime to its plan's egress cap (EXC-899).
// A runtime takes its cap at creation and when its allowlist changes, so without this a plan change, a
// monthly throttle or FEATURE_FREELIMITS turned on would never reach a runtime that already exists. It
// only sets the cap on a runtime that exists, in place. A project whose monthly state cannot be read is
// left as it is. A single host has one shared runtime, with no per-project pod to cap.
func (h *FunctionHandler) EnforceRuntimeLimits(ctx context.Context) {
	if h.k8sClient == nil || h.instanceStore == nil || !h.limits.Enabled(ctx) {
		return
	}
	instances, err := h.instanceStore.FindAll()
	if err != nil {
		log.Printf("function plan limits: list projects: %v", err)
		return
	}
	seen := map[string]bool{}
	changedLast := false
	for _, inst := range instances {
		if inst.Namespace == "" || seen[inst.ProjectID] {
			continue
		}
		seen[inst.ProjectID] = true
		if changedLast {
			h.pauseBetweenRuntimes(ctx)
		}
		if ctx.Err() != nil {
			return
		}
		changedLast = h.capRuntime(ctx, inst.ProjectID, inst.Namespace)
	}
}

// capRuntime answers whether it changed the project's runtime.
func (h *FunctionHandler) capRuntime(ctx context.Context, projectID, namespace string) bool {
	want, known := h.limits.ForProjectChecked(ctx, projectID)
	if !known {
		return false
	}
	changed, err := h.k8sClient.ApplyFunctionRuntimeCap(ctx, namespace, want.EgressBitsPerSecond)
	if err != nil {
		log.Printf("function plan limits: %s: %v", projectID, err)
		return false
	}
	return changed
}

func (h *FunctionHandler) pauseBetweenRuntimes(ctx context.Context) {
	pause := runtimeLimitPause
	if h.runtimeLimitWait > 0 {
		pause = h.runtimeLimitWait
	}
	select {
	case <-ctx.Done():
	case <-time.After(pause):
	}
}
