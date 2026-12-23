package handler

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// A provider sign-in refusal reaches Studio as a code. A code Studio has no
// sentence for reads "Sign-in failed", which tells the person nothing.
func TestEveryOAuthRefusalCodeHasAStudioSentence(t *testing.T) {
	words, err := os.ReadFile("../../../frontend/src/components/auth/ProviderSignIn.tsx")
	if err != nil {
		t.Fatal(err)
	}
	code := regexp.MustCompile(`(?:signInRefusal\(|oauth: +)"([a-z_]+)"`)
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range code.FindAllStringSubmatch(string(source), -1) {
			found++
			if !strings.Contains(string(words), "\n  "+match[1]+": '") {
				t.Errorf("%s refuses with %q, which ProviderSignIn has no sentence for", file, match[1])
			}
		}
	}
	if found == 0 {
		t.Fatal("no refusal codes found; the pattern no longer matches the code")
	}
}
