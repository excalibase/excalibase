package imagedigest

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// EXC-1468: a client taken past repositoryVia has no second try and, since the limit moved there, no time limit either.
func TestOnlyRepositoryViaTakesTheRegistryClient(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	uses := regexp.MustCompile(`\b(r|resolver)\.(client|internal)\b[^\n]*`)
	allowed := map[string]bool{"r.client, r.plainHTTP": true, "r.internal, route.PlainHTTP": true, "resolver.internal = &http.Client{Transport: &http.Transport{": true}
	found := 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, use := range uses.FindAllString(string(source), -1) {
			found++
			if !allowed[use] {
				t.Errorf("%s: %q goes past repositoryVia, so nobody asks a second time and nothing ends the wait", file, use)
			}
		}
	}
	if found != len(allowed) {
		t.Errorf("found %d uses, want %d", found, len(allowed))
	}
}
