package dbguard

import (
	"net/netip"
	"testing"
)

func TestCloudflareRanges_ParseAndAreCanonical(t *testing.T) {
	if len(cloudflareRanges) < 20 {
		t.Fatalf("only %d ranges: the list was cut", len(cloudflareRanges))
	}
	var v4, v6 int
	for _, prefix := range cloudflareRanges {
		if prefix != prefix.Masked() {
			t.Errorf("%s has host bits set", prefix)
		}
		if prefix.Addr().Is4() {
			v4++
		} else {
			v6++
		}
	}
	if v4 == 0 || v6 == 0 {
		t.Fatalf("v4 %d, v6 %d: both families are needed", v4, v6)
	}
}

func TestCloudflareRanges_CoverTheirAddressesAndNotOurNeighbours(t *testing.T) {
	covered := func(raw string) bool {
		address := netip.MustParseAddr(raw)
		for _, prefix := range cloudflareRanges {
			if prefix.Contains(address) {
				return true
			}
		}
		return false
	}
	for _, in := range []string{"173.245.48.1", "104.16.0.1", "172.67.1.1", "2606:4700::1", "2a06:98c0::1"} {
		if !covered(in) {
			t.Errorf("%s should be a Cloudflare address", in)
		}
	}
	for _, out := range []string{"203.0.113.50", "8.8.8.8", "2001:db8::1"} {
		if covered(out) {
			t.Errorf("%s is not Cloudflare", out)
		}
	}
}
