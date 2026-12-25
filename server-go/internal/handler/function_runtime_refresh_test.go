package handler

import "testing"

// EXC-1290: the spec a runtime is brought to can be built again, so a retried write carries what is wanted then.
func TestTheRuntimeSpecCanBeBuiltAgain(t *testing.T) {
	h := &FunctionHandler{runtimeImage: "a"}
	spec := h.liveRuntimeSpec("proj-a")
	h.runtimeImage = "b"
	if spec.Image != "a" || spec.Refresh == nil {
		t.Fatalf("spec %q, refresh set %v", spec.Image, spec.Refresh != nil)
	}
	if again := spec.Refresh(); again.Image != "b" || again.Refresh == nil {
		t.Fatalf("built again %q, refresh set %v", again.Image, again.Refresh != nil)
	}
}
