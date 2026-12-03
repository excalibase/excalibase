package provisioner

import (
	"slices"
	"testing"
)

// EXC-683: a tenant database must not hold NET_RAW, or it could forge a platform container's address.
func TestEveryContainerLosesNetRaw(t *testing.T) {
	if got := capDrop(false); !slices.Equal(got, []string{"NET_RAW"}) {
		t.Fatalf("a tenant container drops %v", got)
	}
	if got := capDrop(true); !slices.Equal(got, []string{"ALL"}) {
		t.Fatalf("a hardened container drops %v", got)
	}
}
