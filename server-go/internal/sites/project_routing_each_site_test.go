package sites_test

import (
	"context"
	"testing"
)

// One site whose hostname cannot be written keeps no other site of the project closed after a release, and none open
// after a suspension; the failure is still reported, so the whole is tried again.
func TestOneSiteThatFailsHoldsUpNoOtherSite(t *testing.T) {
	for _, bad := range []string{"aaa", "mmm", "zzz"} {
		h := newHarness(t)
		for _, name := range []string{"aaa", "mmm", "zzz"} {
			if _, err := h.deploy(t, h.createSite(t, name), viteDist(t)); err != nil {
				t.Fatal(err)
			}
		}
		ctx := context.Background()
		h.publisher.FailHost = bad + ".excalibase.app"
		if err := h.service.UnrouteProjectSites(ctx, testProject); err == nil || len(h.publisher.Hosts) != 1 {
			t.Errorf("%s fails to close: %v, still open %v", bad, err, h.publisher.Hosts)
		}
		h.publisher.FailHost = ""
		if err := h.service.UnrouteProjectSites(ctx, testProject); err != nil || len(h.publisher.Hosts) != 0 {
			t.Fatalf("not closed: %v %v", err, h.publisher.Hosts)
		}
		h.publisher.FailHost = bad + ".excalibase.app"
		if err := h.service.RouteProjectSites(ctx, testProject); err == nil || len(h.publisher.Hosts) != 2 {
			t.Errorf("%s fails to open: %v, open %v", bad, err, h.publisher.Hosts)
		}
	}
}
