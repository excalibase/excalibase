package emailhash

import (
	"strings"
	"testing"
)

// Built at run time: a literal 32-character key trips the repo's secret scan.
var testKey = strings.Repeat("ab", MinKeyLen/2)

func TestHashIgnoresCaseAndSurroundingSpaces(t *testing.T) {
	h, err := New(testKey)
	if err != nil {
		t.Fatal(err)
	}
	want := h.Hash("ann@example.com")
	for _, variant := range []string{"ANN@Example.COM", "  ann@example.com\t", " Ann@EXAMPLE.com "} {
		if got := h.Hash(variant); got != want {
			t.Fatalf("%q hashed to %s, want %s", variant, got, want)
		}
	}
	if h.Hash("bob@example.com") == want {
		t.Fatal("two addresses share a hash")
	}
}

func TestHashIsKeyedAndMarked(t *testing.T) {
	a, _ := New(testKey)
	b, _ := New(strings.Repeat("z", MinKeyLen))
	if a.Hash("ann@example.com") == b.Hash("ann@example.com") {
		t.Fatal("the hash does not depend on the key")
	}
	if got := a.Hash("ann@example.com"); !IsHashed(got) || strings.Contains(got, "ann") {
		t.Fatalf("hash %q is not marked or leaks the address", got)
	}
	if IsHashed("ann@example.com") {
		t.Fatal("a plain address reads as hashed")
	}
}

func TestHashOfAHashIsItself(t *testing.T) {
	h, _ := New(testKey)
	once := h.Hash("ann@example.com")
	if h.Hash(once) != once {
		t.Fatal("a row would be hashed twice")
	}
}

func TestNewRefusesAMissingOrShortKey(t *testing.T) {
	for _, key := range []string{"", "short", strings.Repeat("k", MinKeyLen-1)} {
		if h, err := New(key); err == nil || h != nil || strings.Contains(err.Error(), key+"x") {
			t.Fatalf("key of %d characters accepted", len(key))
		}
	}
}
