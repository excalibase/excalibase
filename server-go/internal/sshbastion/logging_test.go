package sshbastion

import (
	"net"
	"strings"
	"testing"
)

func TestClientIPReadsEveryAddressKind(t *testing.T) {
	cases := map[string]struct {
		addr net.Addr
		want string
	}{
		"tcp v4":        {&net.TCPAddr{IP: net.ParseIP("198.51.100.7"), Port: 5}, "198.51.100.7"},
		"tcp v4 in v6":  {&net.TCPAddr{IP: net.ParseIP("::ffff:198.51.100.7"), Port: 5}, "198.51.100.7"},
		"tcp v6":        {&net.TCPAddr{IP: net.ParseIP("2001:db8::1"), Port: 5}, "2001:db8::1"},
		"other network": {&net.UDPAddr{IP: net.ParseIP("203.0.113.9"), Port: 5}, "203.0.113.9"},
		"no port":       {&net.UnixAddr{Name: "/run/x.sock", Net: "unix"}, ""},
	}
	for name, tc := range cases {
		if got := clientIP(tc.addr); got != tc.want {
			t.Errorf("%s: clientIP = %q, want %q", name, got, tc.want)
		}
	}
}

func TestLogFieldEscapesAndTruncates(t *testing.T) {
	if got := logField("forbidden"); got != "forbidden" {
		t.Errorf("plain code changed: %q", got)
	}
	if got := logField("a\nfake=entry\x00"); strings.ContainsAny(got, "\n\x00") {
		t.Errorf("control bytes kept: %q", got)
	}
	if got := logField(strings.Repeat("é", 100)); got != strings.Repeat("\\u00e9", maxLogFieldRunes) {
		t.Errorf("not cut to 64 runes: %q", got)
	}
}
