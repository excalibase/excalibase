package dockerapps

import (
	"slices"
	"strings"
)

// fakeImageID is the id of the image a reference was pulled as.
func fakeImageID(ref string) string {
	if strings.HasPrefix(ref, "sha256:") {
		return ref
	}
	return "sha256:" + shortHash(ref, 64)
}

// holdsImage reports whether the image was pulled, asked for by its reference or its id. The caller holds f.mu.
func (f *fakeEngine) holdsImage(ref string) bool {
	return slices.ContainsFunc(f.pulled, func(pulled string) bool { return pulled == ref || fakeImageID(pulled) == ref })
}
