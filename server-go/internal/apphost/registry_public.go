package apphost

import (
	"errors"
	"net/netip"
	"slices"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/publicaddr"
)

// ErrPrivateRegistry refuses a registry no one outside the customer's own
// network can reach. The text is shown to the customer as is.
var ErrPrivateRegistry = errors.New("that registry address is private; use a registry that is reachable from the internet")

// CheckPublicRegistryHost refuses a normalized registry host that is a private
// or internal address: an IP literal in a private range, localhost, a name
// with one label, and names that only resolve inside a network (.local,
// .internal, .svc ...). A host the self-hosted operator listed (host and port
// as written) is the operator's own registry and passes. A name that resolves
// to a private address is not caught here; the platform refuses to dial it
// when it is used.
func CheckPublicRegistryHost(host string, allowed []string) error {
	if slices.Contains(allowed, host) {
		return nil
	}
	name := registryHostName(host)
	if addr, err := netip.ParseAddr(name); err == nil {
		if publicaddr.ClassifyAddr(addr) != nil {
			return ErrPrivateRegistry
		}
		return nil
	}
	if !strings.Contains(name, ".") || name == "localhost" || publicaddr.IsInternalName(name) {
		return ErrPrivateRegistry
	}
	return nil
}

// registryHostName drops the port and the brackets of an IPv6 literal.
func registryHostName(host string) string {
	if strings.HasPrefix(host, "[") {
		if end := strings.Index(host, "]"); end > 0 {
			return host[1:end]
		}
		return host
	}
	name, _, _ := strings.Cut(host, ":")
	return name
}
