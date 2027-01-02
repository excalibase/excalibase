package mcpserver

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// removedStoreWords is where the words of the removed document store may still stand, and why.
var removedStoreWords = map[string]string{
	"OPERATOR.md":                    "old tables stay in the customer's database",
	"docs/api-permissions.md":        "old tables still count when a live collection is switched on",
	"docs/functions-transactions.md": "says that ctx.db throws",
}

// A function has no document store (EXC-1392); it reaches its data through the API or at EXCALIBASE_DB_URL.
func TestDocsNameTheRemovedStoreOnlyWhereItIsTrue(t *testing.T) {
	old := regexp.MustCompile(`(?i)defineSchema|nosql|ctx\.db|functions-schema`)
	pages, err := filepath.Glob("../../../docs/*.md")
	if err != nil || len(pages) == 0 {
		t.Fatalf("no documents found: %v", err)
	}
	for _, page := range append(pages, "../../../OPERATOR.md", "../../../README.md") {
		name := strings.TrimPrefix(filepath.ToSlash(page), "../../../")
		if word := old.FindString(readText(t, page)); word != "" && removedStoreWords[name] == "" {
			t.Errorf("%s names %s, which functions no longer have", name, word)
		}
	}
	data := readText(t, "../../../docs/functions-transactions.md")
	for _, must := range []string{"EXCALIBASE_DB_URL", "EXCALIBASE_DB_CA_CERT", "secret key"} {
		if !strings.Contains(data, must) {
			t.Errorf("docs/functions-transactions.md does not name %s", must)
		}
	}
}
