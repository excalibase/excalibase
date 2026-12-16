package routepolicy

import "testing"

func TestSamePatternIgnoresTheTrailingSlashChiDrops(t *testing.T) {
	for _, tc := range []struct {
		looked, routed string
		same           bool
	}{
		{"/api/orgs/{orgId}/", "/api/orgs/{orgId}", true},
		{"/api/orgs/{orgId}", "/api/orgs/{orgId}/", true},
		{"/api/orgs/{orgId}", "/api/orgs/{orgId}", true},
		{"/api/auth/me", "/api/auth/{thing}", false},
		{"/api/auth/me", "", false},
		{"/", "/", true},
	} {
		if got := SamePattern(tc.looked, tc.routed); got != tc.same {
			t.Errorf("SamePattern(%q, %q) = %v, want %v", tc.looked, tc.routed, got, tc.same)
		}
	}
}
