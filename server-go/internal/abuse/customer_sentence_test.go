package abuse

import (
	"strings"
	"testing"
)

// A refusal is also stored as the reason of a failed deploy: the customer reads what is refused, never what matched.
func TestARefusalsCustomerSentenceNamesNoSignature(t *testing.T) {
	proxy := &ProxyRefusal{Finding: Finding{Signature: "xray"}}
	for name, refusal := range map[string]struct {
		said interface{ CustomerSentence() string }
		want string
	}{
		"a proxy":           {proxy, "looks like a proxy or VPN node"},
		"a code variable":   {&CodeLoadRefusal{Variables: []string{"NODE_OPTIONS"}}, "NODE_OPTIONS loads code"},
		"a closed registry": {&RegistryRefusal{Host: "bad.example.test"}, "images from bad.example.test are not allowed"},
	} {
		got := refusal.said.CustomerSentence()
		if !strings.Contains(got, refusal.want) || strings.Contains(got, proxy.Finding.Signature) {
			t.Errorf("%s: %q", name, got)
		}
	}
}
