package handler

import (
	"net/http"
	"net/netip"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// The account page shows where a session was opened, coarsely: enough for a person to recognise their
// own browser, not enough to track them. An IPv4 address keeps its /24, an IPv6 one its /48, and the
// user agent becomes a browser-and-system label; the full address and raw agent are never stored.
const (
	sessionNetworkBitsV4 = 24
	sessionNetworkBitsV6 = 48
	otherBrowser         = "Other browser"
)

// sessionOrigin is what a sign-in records about the session it opens.
func sessionOrigin(r *http.Request, method string) domain.StudioSessionOrigin {
	return domain.StudioSessionOrigin{Method: method, Network: coarseNetwork(clientIP(r)), Agent: coarseAgent(r.UserAgent())}
}

func coarseNetwork(address string) string {
	ip, err := netip.ParseAddr(address)
	if err != nil {
		return ""
	}
	ip = ip.Unmap()
	bits := sessionNetworkBitsV6
	if ip.Is4() {
		bits = sessionNetworkBitsV4
	}
	prefix, err := ip.Prefix(bits)
	if err != nil {
		return ""
	}
	return prefix.String()
}

// agentRule names a browser or a system when its marker is in the user agent; the first match wins,
// so the more specific markers (Edge before Chrome, Chrome before Safari) come first.
type agentRule struct{ marker, name string }

var (
	browserRules = []agentRule{{"Edg/", "Edge"}, {"OPR/", "Opera"}, {"Firefox/", "Firefox"}, {"Chrome/", "Chrome"}, {"CriOS/", "Chrome"}, {"Safari/", "Safari"}}
	systemRules  = []agentRule{{"Android", "Android"}, {"iPhone", "iOS"}, {"iPad", "iOS"}, {"Windows", "Windows"}, {"Mac OS X", "macOS"}, {"CrOS", "ChromeOS"}, {"Linux", "Linux"}}
)

func coarseAgent(userAgent string) string {
	if userAgent == "" {
		return ""
	}
	browser, system := firstRule(browserRules, userAgent), firstRule(systemRules, userAgent)
	if browser == "" || system == "" {
		return otherBrowser
	}
	return browser + " on " + system
}

func firstRule(rules []agentRule, userAgent string) string {
	for _, rule := range rules {
		if strings.Contains(userAgent, rule.marker) {
			return rule.name
		}
	}
	return ""
}
