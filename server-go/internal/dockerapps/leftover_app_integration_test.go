//go:build integration

package dockerapps

import (
	"context"
	"testing"
	"time"
)

// A test run that is stopped leaves its app on the Docker host, and the runtime finds apps by their
// labels on the whole host: the next rig must not take that app for its own.
func TestRealEngineARigLeavesAStoppedRunsAppAlone(t *testing.T) {
	left := newRealRig(t)
	left.deploy(left.itApp("old"), "dep-old")
	leftover := left.serving()

	rig := newRealRig(t)
	ctx := context.Background()
	rig.deploy(rig.itApp("one"), "dep-1")
	if body, err := rig.fromEdge(rig.serving()); err != nil || body != "one" {
		t.Fatalf("beside a leftover app: %q (%v)", body, err)
	}
	if err := rig.rt.DeleteAppWorkload(ctx, rig.db, rig.appID("it"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if body, err := left.fromEdge(leftover); err != nil || body != "old" {
		t.Fatalf("the other rig's app after this one's delete: %q (%v)", body, err)
	}
}
