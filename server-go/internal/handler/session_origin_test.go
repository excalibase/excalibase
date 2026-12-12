package handler

import "testing"

func TestCoarseNetworkKeepsOnlyTheNetwork(t *testing.T) {
	cases := map[string]string{
		"203.0.113.77":             "203.0.113.0/24",
		"2001:db8:abcd:12::1":      "2001:db8:abcd::/48",
		"::ffff:198.51.100.9":      "198.51.100.0/24",
		"":                         "",
		"not-an-address":           "",
		"2001:db8:abcd:ffff:1::42": "2001:db8:abcd::/48",
	}
	for in, want := range cases {
		if got := coarseNetwork(in); got != want {
			t.Errorf("coarseNetwork(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCoarseAgentNamesOnlyTheBrowserAndSystem(t *testing.T) {
	cases := map[string]string{
		firefoxOnLinux: "Firefox on Linux",
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36":                   "Chrome on macOS",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36 Edg/131.0.2903.86":       "Edge on Windows",
		"Mozilla/5.0 (iPhone; CPU iPhone OS 17_6 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.6 Mobile/15E148 Safari/604.1": "Safari on iOS",
		"Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Mobile Safari/537.36":                   "Chrome on Android",
		"curl/8.5.0": "Other browser",
		"":           "",
	}
	for in, want := range cases {
		if got := coarseAgent(in); got != want {
			t.Errorf("coarseAgent(%q) = %q, want %q", in, got, want)
		}
	}
}
