package config

import (
	"fmt"
	"os"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// DBIPv6 is where each public database's own IPv6 address comes from (EXC-925):
// the node's /64, the part of it the MetalLB pool announces, the node's own
// addresses in it (never handed out) and the pool's name. All four or none;
// none leaves databases IPv4-only whatever the dbipv6 flag says, and a
// publish with the flag on is then refused with the reason.
type DBIPv6 struct {
	Prefix        string
	Pool          string
	NodeAddresses string
	MetalLBPool   string
}

func loadDBIPv6() DBIPv6 {
	return DBIPv6{
		Prefix:        strings.TrimSpace(os.Getenv("EXCALIBASE_DB_IPV6_PREFIX")),
		Pool:          strings.TrimSpace(os.Getenv("EXCALIBASE_DB_IPV6_POOL")),
		NodeAddresses: strings.TrimSpace(os.Getenv("EXCALIBASE_DB_IPV6_NODE_ADDRESSES")),
		MetalLBPool:   strings.TrimSpace(os.Getenv("EXCALIBASE_DB_IPV6_METALLB_POOL")),
	}
}

func (d DBIPv6) set() bool {
	return d.Prefix != "" || d.Pool != "" || d.NodeAddresses != "" || d.MetalLBPool != ""
}

// Range parses the setting; an unset one is the zero range.
func (d DBIPv6) Range() (domain.DBIPv6Range, error) {
	if !d.set() {
		return domain.DBIPv6Range{}, nil
	}
	nodes := strings.Split(d.NodeAddresses, ",")
	for _, node := range nodes {
		if strings.TrimSpace(node) == "" {
			return domain.DBIPv6Range{}, fmt.Errorf("%w: EXCALIBASE_DB_IPV6_NODE_ADDRESSES has an empty entry", domain.ErrInvalidDBIPv6Range)
		}
	}
	return domain.ParseDBIPv6Range(d.Prefix, d.Pool, nodes)
}

func (d DBIPv6) validate() error {
	if !d.set() {
		return nil
	}
	if d.Prefix == "" || d.Pool == "" || d.NodeAddresses == "" || d.MetalLBPool == "" {
		return fmt.Errorf("EXCALIBASE_DB_IPV6_PREFIX, _POOL, _NODE_ADDRESSES and _METALLB_POOL are set together or not at all")
	}
	if !metalLBPoolName.MatchString(d.MetalLBPool) {
		return fmt.Errorf("EXCALIBASE_DB_IPV6_METALLB_POOL: %q is not a MetalLB pool name", d.MetalLBPool)
	}
	if _, err := d.Range(); err != nil {
		return fmt.Errorf("EXCALIBASE_DB_IPV6: %w", err)
	}
	return nil
}
