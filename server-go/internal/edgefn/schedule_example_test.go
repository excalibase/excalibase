package edgefn

import (
	"os"
	"strings"
	"testing"
)

// The example Studio offers for a schedule, bundled as a deploy bundles it.
func TestTheScheduleExampleOfStudioBundlesWithItsJob(t *testing.T) {
	src, err := os.ReadFile("../../../frontend/src/components/functions/v2/scheduleExample.txt")
	if err != nil {
		t.Fatal(err)
	}
	code := strings.ReplaceAll(string(src), "__FUNCTION_ID__", "nightly")
	fn := &Function{ProjectID: "proj_p1", ID: "nightly", Name: "N", Files: []File{{Path: "index.ts", Content: code}}}
	out, err := fn.Bundle()
	if err != nil {
		t.Fatal(err)
	}
	if !ImportsCronJobs(out) {
		t.Fatalf("the bundle is not seen as one with cron jobs: %s", out)
	}
	// The runtime's own test of the example writes this name by hand.
	if !strings.Contains(out, "npm:@excalibase/server@0.13.0") {
		t.Errorf("the library's pinned name changed, deno-server/test/schedule_example.test.ts must follow: %s", out)
	}
}
