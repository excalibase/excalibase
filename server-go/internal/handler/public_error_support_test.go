package handler

import (
	"regexp"
	"strings"
	"testing"
)

// platformWords are what a customer must never read in an answer: a platform's own machinery.
var platformWords = []string{"node", "namespace", "vault", "bucket", "pod", "cluster", "chart", "APP_", "kubernetes", "cilium", "moco", "loki", "pq:"}

var figureWithUnit = regexp.MustCompile(`\d+\s?(Mi|Gi|Ti)\b`)
var urlOrAddress = regexp.MustCompile(`https?://|\b\d{1,3}(\.\d{1,3}){3}\b`)

// assertNoPlatformWords fails when a sentence a customer reads names the platform's machinery.
func assertNoPlatformWords(t *testing.T, sentence string) {
	t.Helper()
	lower := strings.ToLower(sentence)
	for _, word := range platformWords {
		if strings.Contains(lower, strings.ToLower(word)) {
			t.Errorf("customer text %q names %q", sentence, word)
		}
	}
	if figureWithUnit.MatchString(sentence) || urlOrAddress.MatchString(sentence) {
		t.Errorf("customer text %q carries a figure with a unit, a URL or an address", sentence)
	}
}
