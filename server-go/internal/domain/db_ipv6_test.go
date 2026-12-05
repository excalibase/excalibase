package domain

import (
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"
)

const (
	testIPv6Prefix = "2001:db8:0:2a::/64"
	testIPv6Node   = "2001:db8:0:2a::5"
)

func mustRange(t *testing.T, prefix, pool string, nodes ...string) DBIPv6Range {
	t.Helper()
	got, err := ParseDBIPv6Range(prefix, pool, nodes)
	if err != nil {
		t.Fatalf("ParseDBIPv6Range(%q, %q, %v): %v", prefix, pool, nodes, err)
	}
	return got
}

func TestParseDBIPv6RangeRefusesAnythingButASlash64(t *testing.T) {
	cases := map[string]string{
		"a /56":             "2001:db8:0:2a00::/56",
		"a /80":             "2001:db8:0:2a::/80",
		"host bits":         "2001:db8:0:2a::1/64",
		"IPv4":              "203.0.113.0/24",
		"IPv4-mapped":       "::ffff:203.0.113.0/120",
		"not a CIDR":        "2001:db8:0:2a::",
		"empty":             "",
		"link-local /64":    "fe80::/64",
		"multicast /64":     "ff02::/64",
		"unique-local typo": "fd00::/63",
	}
	for name, prefix := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ParseDBIPv6Range(prefix, prefix, nil)
			if !errors.Is(err, ErrInvalidDBIPv6Range) {
				t.Fatalf("want ErrInvalidDBIPv6Range for %q, got %v", prefix, err)
			}
		})
	}
}

func TestParseDBIPv6RangeRefusesAPoolOutsideThePrefix(t *testing.T) {
	for _, pool := range []string{"2001:db8:0:2b::/120", "2001:db8::/48", "2001:db8:0:2a::10/120", "garbage"} {
		if _, err := ParseDBIPv6Range(testIPv6Prefix, pool, nil); !errors.Is(err, ErrInvalidDBIPv6Range) {
			t.Fatalf("pool %q: want a refusal, got %v", pool, err)
		}
	}
}

func TestParseDBIPv6RangeRefusesANodeAddressOutsideThePrefix(t *testing.T) {
	_, err := ParseDBIPv6Range(testIPv6Prefix, "2001:db8:0:2a::100/120", []string{"2001:db8:0:2b::1"})
	if !errors.Is(err, ErrInvalidDBIPv6Range) || !strings.Contains(err.Error(), "2001:db8:0:2b::1") {
		t.Fatalf("want a refusal naming the address, got %v", err)
	}
	if _, err := ParseDBIPv6Range(testIPv6Prefix, "2001:db8:0:2a::100/120", []string{"not-an-ip"}); !errors.Is(err, ErrInvalidDBIPv6Range) {
		t.Fatalf("want a refusal for a bad address, got %v", err)
	}
}

func TestDBIPv6RangeSkipsAnycastLoopbackStyleAndNodeAddresses(t *testing.T) {
	// A /126 pool at the bottom of the /64 holds ::0..::3; ::0, ::1 and the
	// node's ::2 are never handed out, so ::3 is the only candidate.
	pool := mustRange(t, testIPv6Prefix, "2001:db8:0:2a::/126", "2001:db8:0:2a::2")
	for i := 0; i < 50; i++ {
		got, err := pool.Pick(nil, func() uint64 { return uint64(i) })
		if err != nil || got != netip.MustParseAddr("2001:db8:0:2a::3") {
			t.Fatalf("pick = %v, %v; want ::3", got, err)
		}
	}
}

func TestDBIPv6RangePickSkipsUsedAndRunsOut(t *testing.T) {
	pool := mustRange(t, testIPv6Prefix, "2001:db8:0:2a::100/126")
	used := map[netip.Addr]bool{}
	var picked []netip.Addr
	for range 4 {
		got, err := pool.Pick(used, func() uint64 { return 7 })
		if err != nil {
			t.Fatalf("pick %d: %v", len(picked), err)
		}
		if used[got] || !pool.Contains(got) {
			t.Fatalf("picked %v twice or outside the pool", got)
		}
		used[got] = true
		picked = append(picked, got)
	}
	if _, err := pool.Pick(used, func() uint64 { return 0 }); !errors.Is(err, ErrDBIPv6Exhausted) {
		t.Fatalf("a full pool must say so, got %v", err)
	}
}

func TestDBIPv6RangePickInAHugePoolDrawsRandomly(t *testing.T) {
	pool := mustRange(t, testIPv6Prefix, testIPv6Prefix, testIPv6Node)
	draws := []uint64{0, 1, 5, 0xdb00}
	next := 0
	random := func() uint64 { draw := draws[next%len(draws)]; next++; return draw }
	got, err := pool.Pick(nil, random)
	if err != nil || got != netip.MustParseAddr("2001:db8:0:2a::db00") {
		t.Fatalf("pick = %v, %v; want ::db00 after skipping ::0, ::1 and the node", got, err)
	}
	used := map[netip.Addr]bool{netip.MustParseAddr("2001:db8:0:2a::db00"): true}
	if _, err := pool.Pick(used, func() uint64 { return 0xdb00 }); !errors.Is(err, ErrDBIPv6Exhausted) {
		t.Fatalf("draws that never land on a free address must give up, got %v", err)
	}
}

func TestDBIPv6RangeContains(t *testing.T) {
	pool := mustRange(t, testIPv6Prefix, "2001:db8:0:2a::100/120", testIPv6Node)
	if !pool.Contains(netip.MustParseAddr("2001:db8:0:2a::1ff")) {
		t.Fatal("::1ff is in the pool")
	}
	for _, out := range []string{"2001:db8:0:2a::200", "2001:db8:0:2a::5", "203.0.113.1"} {
		if pool.Contains(netip.MustParseAddr(out)) {
			t.Fatalf("%s is not a candidate", out)
		}
	}
}

func TestDBIPv6ServiceRenderingKeepsEachFamilyToItself(t *testing.T) {
	cases := []struct {
		name     string
		ranges   []string
		enforced bool
		deny     bool
		want     []string
		wantDeny bool
	}{
		{"no list renders open, as the IPv4 Service does", nil, false, false, nil, false},
		{"allow any renders open", nil, true, false, nil, false},
		{"IPv4-only list keeps IPv6 closed", []string{"198.51.100.7/32"}, true, false, []string{DBIPv6ClosedSourceRange}, false},
		{"IPv6 entries are kept, IPv4 ones dropped", []string{"198.51.100.7/32", "2001:db8:1::/48"}, true, false, []string{"2001:db8:1::/48"}, false},
		{"an IPv4 ban leaves IPv6 open", []string{"198.51.100.7/32"}, true, true, nil, false},
		{"an IPv6 ban is a deny list of IPv6 entries only", []string{"2001:db8:dead::5/128"}, true, true, []string{"2001:db8:dead::5/128"}, true},
		{"a mixed ban keeps only its IPv6 entries as denied", []string{"198.51.100.7/32", "2001:db8:dead::5/128"}, true, true, []string{"2001:db8:dead::5/128"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, deny := DBIPv6ServiceRendering(tc.ranges, tc.enforced, tc.deny)
			if !slices.Equal(got, tc.want) || deny != tc.wantDeny {
				t.Fatalf("ranges = %v deny = %v, want %v %v", got, deny, tc.want, tc.wantDeny)
			}
		})
	}
}

// The closed marker is RFC 6666's discard-only prefix: no client sends from it.
func TestDBIPv6ClosedSourceRangeIsTheDiscardPrefix(t *testing.T) {
	prefix := netip.MustParsePrefix(DBIPv6ClosedSourceRange)
	if prefix != netip.MustParsePrefix("100::/64") || DBIPv6ClosedSourceRange != "100::/64" {
		t.Fatalf("closed marker = %s", DBIPv6ClosedSourceRange)
	}
}

// RFC 2526 reserves the top 128 interface ids of a /64 for subnet anycast.
func TestDBIPv6RangeSkipsTheReservedAnycastIDs(t *testing.T) {
	pool := mustRange(t, testIPv6Prefix, "2001:db8:0:2a:ffff:ffff:ffff:ff00/120")
	if pool.Contains(netip.MustParseAddr("2001:db8:0:2a:ffff:ffff:ffff:ff80")) {
		t.Fatal("::ff80 and above are reserved")
	}
	used := map[netip.Addr]bool{}
	for range 128 {
		got, err := pool.Pick(used, func() uint64 { return 3 })
		if err != nil {
			t.Fatal(err)
		}
		used[got] = true
	}
	if _, err := pool.Pick(used, func() uint64 { return 3 }); !errors.Is(err, ErrDBIPv6Exhausted) {
		t.Fatalf("only 128 addresses are usable, got %v", err)
	}
}

func TestDBIPv6RangeUnconfiguredRefusesToPick(t *testing.T) {
	var unset DBIPv6Range
	if unset.Configured() {
		t.Fatal("the zero range is not configured")
	}
	if _, err := unset.Pick(nil, func() uint64 { return 0 }); !errors.Is(err, ErrInvalidDBIPv6Range) {
		t.Fatalf("want a refusal, got %v", err)
	}
}
