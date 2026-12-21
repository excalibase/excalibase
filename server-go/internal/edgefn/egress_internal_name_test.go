package edgefn

import (
	"errors"
	"strings"
	"testing"
)

// An internal cluster name is refused for what it is, and the refusal does not repeat the name (EXC-1055).
func TestParseEgressHosts_InternalClusterNameIsNamedAsSuch(t *testing.T) {
	for _, entry := range []string{
		"provisioning.excalibase-platform.svc", "kubernetes.default.svc", "kubernetes.default.svc:443",
		"platform-db.excalibase-platform.svc.cluster.local", "*.excalibase-platform.svc",
	} {
		_, err := ParseEgressHosts([]string{entry})
		if !errors.Is(err, ErrInvalidEgressHost) {
			t.Fatalf("%q: err = %v", entry, err)
		}
		if !strings.Contains(err.Error(), "internal cluster name") {
			t.Errorf("%q: %q does not say it is an internal cluster name", entry, err)
		}
		if strings.Contains(err.Error(), "excalibase") || strings.Contains(err.Error(), "kubernetes") || strings.Contains(err.Error(), "svc") {
			t.Errorf("%q: %q echoes the internal name", entry, err)
		}
	}
}

// Control: a public name that is merely malformed keeps the plain refusal.
func TestParseEgressHosts_MalformedPublicNameIsNotCalledInternal(t *testing.T) {
	_, err := ParseEgressHosts([]string{"bad_name.example.com"})
	if err == nil || strings.Contains(err.Error(), "internal cluster name") {
		t.Fatalf("err = %v", err)
	}
}
