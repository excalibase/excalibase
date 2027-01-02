package egresscap

import (
	"strings"
	"testing"
)

// Only staff lift the limit early, with or without a support address on the install (EXC-1640).
func TestTheAllowanceMailNamesSupport(t *testing.T) {
	for _, address := range []string{"", "help@example.test"} {
		body := NewMailNotifier(nil, nil, MailConfig{SupportEmail: address}).body("shop", Notice{})
		if !strings.Contains(body, "To have the limit lifted sooner, write to support.") {
			t.Errorf("address %q: %s", address, body)
		}
	}
}
