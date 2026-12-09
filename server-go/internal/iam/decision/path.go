package decision

import (
	"net/url"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

// PathVerdict is whether a request's path may be matched to a row at all.
type PathVerdict string

const (
	PathClean      PathVerdict = "clean"
	PathEncoded    PathVerdict = "encoded"
	PathDotSegment PathVerdict = "dot-segment"
)

// CheckPath says whether the path is one the matcher and the handlers will
// read the same way. A "." or ".." segment, in the path or once the raw path is
// decoded, is refused; so is any path whose raw form differs from its decoded
// one, except in the tail of a route that ends in a wildcard, which is where
// an object key lives. The ids before the tail must stay plain. row is the
// route the path matched, or nil when it matched none.
func CheckPath(path, rawPath string, row *routepolicy.Row) PathVerdict {
	if hasDotSegment(path) || rawPath != "" && hasDotSegment(decoded(rawPath)) {
		return PathDotSegment
	}
	if rawPath == "" {
		return PathClean
	}
	if row != nil && escapesOnlyInTail(row.Pattern, rawPath) {
		return PathClean
	}
	return PathEncoded
}

func hasDotSegment(path string) bool {
	for _, segment := range strings.Split(path, "/") {
		if segment == "." || segment == ".." {
			return true
		}
	}
	return false
}

// decoded unescapes each segment of a raw path on its own, so an escaped slash
// stays inside its segment. A segment that does not decode is left as it is.
func decoded(rawPath string) string {
	segments := strings.Split(rawPath, "/")
	for i, segment := range segments {
		if plain, err := url.PathUnescape(segment); err == nil {
			segments[i] = plain
		}
	}
	return strings.Join(segments, "/")
}

// escapesOnlyInTail is whether the raw path is plain up to the wildcard of a
// pattern that ends in one, and so any escape sits in the tail.
func escapesOnlyInTail(pattern, rawPath string) bool {
	head, wildcard := strings.CutSuffix(pattern, "/*")
	if !wildcard {
		return false
	}
	rawSegments := strings.Split(rawPath, "/")
	headSegments := strings.Count(head, "/") + 1
	if len(rawSegments) < headSegments {
		return false
	}
	return !strings.Contains(strings.Join(rawSegments[:headSegments], "/"), "%")
}
