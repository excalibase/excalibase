package iam

import (
	"errors"
	"strings"
)

const (
	maxSegmentLength  = 64
	maxResourceLength = 512
)

// ValidResource reports whether name is a resource a request may name: slash
// separated segments of [A-Za-z0-9._-], none empty, none "." or "..".
func ValidResource(name string) bool {
	if name == "" || len(name) > maxResourceLength {
		return false
	}
	for rest := name; ; {
		segment, tail, more := strings.Cut(rest, "/")
		if !validSegment(segment) {
			return false
		}
		if !more {
			return true
		}
		rest = tail
	}
}

func validSegment(segment string) bool {
	if segment == "" || len(segment) > maxSegmentLength || segment == "." || segment == ".." {
		return false
	}
	for i := 0; i < len(segment); i++ {
		c := segment[i]
		letter := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
		if !letter && (c < '0' || c > '9') && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

type patternKind int

const (
	patternExact patternKind = iota
	patternDescendants
	patternAll
)

// resourcePattern is "*", an exact name, or "X/*". For descendants text is
// "X/" with the slash, so a sibling that merely shares X as a prefix cannot match.
type resourcePattern struct {
	kind patternKind
	text string
}

var errBadPattern = errors.New("not a resource pattern: use *, a name, or a name ending in /*")

func parsePattern(pattern string) (resourcePattern, error) {
	if pattern == "*" {
		return resourcePattern{kind: patternAll}, nil
	}
	if base, isWild := strings.CutSuffix(pattern, "/*"); isWild {
		if !ValidResource(base) {
			return resourcePattern{}, errBadPattern
		}
		return resourcePattern{kind: patternDescendants, text: base + "/"}, nil
	}
	if !ValidResource(pattern) {
		return resourcePattern{}, errBadPattern
	}
	return resourcePattern{kind: patternExact, text: pattern}, nil
}

// matches expects a resource that already passed ValidResource.
func (p resourcePattern) matches(resource string) bool {
	switch p.kind {
	case patternAll:
		return true
	case patternDescendants:
		return strings.HasPrefix(resource, p.text)
	default:
		return resource == p.text
	}
}
