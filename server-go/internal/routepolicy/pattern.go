package routepolicy

import "strings"

// trimSlash drops one trailing slash, which chi's RoutePattern leaves out of
// the pattern it reports for a subtree's root.
func trimSlash(pattern string) string {
	if len(pattern) > 1 {
		return strings.TrimSuffix(pattern, "/")
	}
	return pattern
}

// SamePattern is whether the pattern the route table matched and the pattern
// the router reports once the handler has run are one route.
func SamePattern(lookedUp, routed string) bool {
	return routed != "" && trimSlash(lookedUp) == trimSlash(routed)
}
