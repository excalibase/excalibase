package clientaddr

import (
	"net"
	"strings"
	"testing"
)

func TestParseAllowList(t *testing.T) {
	nets, err := ParseAllowList("203.0.113.0/24, 198.51.100.7,2001:db8::/32")
	if err != nil || len(nets) != 3 {
		t.Fatalf("got %v, %v", nets, err)
	}
	if !ContainsAddr(nets, "198.51.100.7") || !ContainsAddr(nets, "203.0.113.9") || !ContainsAddr(nets, "2001:db8::1") {
		t.Fatal("an address inside the list was not matched")
	}
	if ContainsAddr(nets, "198.51.100.8") || ContainsAddr(nets, "not an ip") || ContainsAddr(nil, "203.0.113.9") {
		t.Fatal("an address outside the list, garbage or an empty list was matched")
	}
}

func TestParseAllowListRefusesWhatWouldOpenTheDoor(t *testing.T) {
	for _, raw := range []string{"0.0.0.0/0", "::/0", "203.0.113.0/24,0.0.0.0/0", "nonsense", "10.0.0.0/33"} {
		if _, err := ParseAllowList(raw); err == nil {
			t.Errorf("%q was accepted", raw)
		} else if !strings.Contains(err.Error(), "allow") {
			t.Errorf("%q: the message does not say it is the allow-list: %v", raw, err)
		}
	}
}

func TestParseAllowListEmptyIsNoList(t *testing.T) {
	nets, err := ParseAllowList("  ")
	if err != nil || nets != nil {
		t.Fatalf("got %v, %v", nets, err)
	}
	_ = net.IP{}
}
