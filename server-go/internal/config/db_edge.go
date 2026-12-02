package config

import (
	"fmt"
	"net/netip"
	"os"
	"strings"
)

// loadDBEdgeAddresses reads DB_EDGE_ADDRESSES: the public IPs a database's
// public port is reached on, comma-separated (EXC-924). Empty by default: with
// none listed, the attack view attributes no drop at the public edge.
func loadDBEdgeAddresses() []string {
	var addresses []string
	for _, entry := range strings.Split(os.Getenv("DB_EDGE_ADDRESSES"), ",") {
		if address := strings.TrimSpace(entry); address != "" {
			addresses = append(addresses, address)
		}
	}
	return addresses
}

// validateDBEdgeAddresses refuses anything but a single, specific IP: a range
// or a name would let the attack view credit drops to the wrong tenant.
func validateDBEdgeAddresses(addresses []string) error {
	for _, entry := range addresses {
		address, err := netip.ParseAddr(entry)
		if err != nil || address.IsUnspecified() {
			return fmt.Errorf("DB_EDGE_ADDRESSES: %q is not a single IP address", entry)
		}
	}
	return nil
}
