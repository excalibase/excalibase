package dbguard

import "net/netip"

// cloudflareRanges are Cloudflare's published proxy ranges (https://www.cloudflare.com/ips-v4
// and ips-v6, as of 2026-12-06). One of these addresses stands for many customers, so
// banning it would cut off every database's users behind it. The list is static on
// purpose: a fetched one would put an external call in a security path. Refresh it from
// those two pages when Cloudflare changes them (OPERATOR.md).
var cloudflareRanges = mustPrefixes([]string{
	"173.245.48.0/20",
	"103.21.244.0/22",
	"103.22.200.0/22",
	"103.31.4.0/22",
	"141.101.64.0/18",
	"108.162.192.0/18",
	"190.93.240.0/20",
	"188.114.96.0/20",
	"197.234.240.0/22",
	"198.41.128.0/17",
	"162.158.0.0/15",
	"104.16.0.0/13",
	"104.24.0.0/14",
	"172.64.0.0/13",
	"131.0.72.0/22",
	"2400:cb00::/32",
	"2606:4700::/32",
	"2803:f800::/32",
	"2405:b500::/32",
	"2405:8100::/32",
	"2a06:98c0::/29",
	"2c0f:f248::/32",
})

func mustPrefixes(raw []string) []netip.Prefix {
	prefixes := make([]netip.Prefix, 0, len(raw))
	for _, entry := range raw {
		prefixes = append(prefixes, netip.MustParsePrefix(entry))
	}
	return prefixes
}
