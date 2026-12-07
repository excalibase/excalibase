package service

import (
	"strings"
	"testing"
)

// A Mongo password reaches mongosh, drivers and copy-paste commands; one that
// starts with "-" or "_" reads as an option there.
func TestGenerateMongoPasswordNeverStartsWithDashOrUnderscore(t *testing.T) {
	for i := 0; i < 20000; i++ {
		password := generateMongoPassword(mongoUserPasswordLength)
		if len(password) != mongoUserPasswordLength {
			t.Fatalf("length %d, want %d", len(password), mongoUserPasswordLength)
		}
		if strings.ContainsRune("-_", rune(password[0])) {
			t.Fatalf("password %q starts with %q", password, password[0])
		}
	}
}

func TestGenerateMongoPasswordFirstCharIsAlphanumericAndVaries(t *testing.T) {
	seen := map[byte]bool{}
	for i := 0; i < 5000; i++ {
		first := generateMongoPassword(mongoUserPasswordLength)[0]
		if !strings.ContainsRune(mongoFirstCharAlphabet, rune(first)) {
			t.Fatalf("first char %q outside the alphabet", first)
		}
		seen[first] = true
	}
	if len(seen) < 55 {
		t.Fatalf("first char took only %d values; want it spread over the alphabet", len(seen))
	}
}
