package shadow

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

// Agrees is whether the pattern the table matched is the route the router
// took. A request that a gate inside a mounted subtree answered never reached
// its leaf, so chi still reports the subtree's open pattern ("/api/admin/*");
// the table's pattern then only has to extend it. Otherwise the two are equal.
func Agrees(lookedUp, routed string) bool {
	if SamePattern(lookedUp, routed) {
		return true
	}
	return strings.HasSuffix(routed, "/*") && PatternExtends(routed, lookedUp)
}

// PatternExtends is whether the looked-up pattern can be the finished form of
// the partial pattern chi reports while middleware is still running: every
// segment matched so far is the same, and the wildcard chi leaves open at the
// end of a mounted subtree is filled in by what follows.
func PatternExtends(partial, lookedUp string) bool {
	head := trimSlash(strings.TrimSuffix(partial, "/*"))
	if head == "" || head == "/" {
		return true
	}
	lookedUp = trimSlash(lookedUp)
	return lookedUp == head || strings.HasPrefix(lookedUp, head+"/")
}
