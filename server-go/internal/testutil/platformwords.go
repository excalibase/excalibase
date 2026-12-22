package testutil

import (
	"regexp"
	"testing"
)

// platformWords are what a customer must never read in a refusal: the platform's own hardware, stores, charts
// and settings (owner rule, 21 Dec: customers never see our internals).
var platformWords = regexp.MustCompile(`(?i)\b(nodes?|namespaces?|vault|buckets?|pods?|clusters?|charts?|env|operator|kubernetes|k8s|budget|platform|slots?|APP_[A-Z_]+)\b|\d+\s?(Ki|Mi|Gi|Ti|MB|GB|%)|https?://|\.svc\b`)

// AssertNoPlatformWords fails the test when text, as a customer reads it, names the platform's internals.
func AssertNoPlatformWords(t testing.TB, text string) {
	t.Helper()
	if found := platformWords.FindString(text); found != "" {
		t.Errorf("%q reaches a customer and names the platform's own %q", text, found)
	}
}
