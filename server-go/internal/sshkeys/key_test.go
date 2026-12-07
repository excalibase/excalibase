package sshkeys

import (
	"strings"
	"testing"
)

func TestNewIDHasThePrefixAndIsRandom(t *testing.T) {
	first, err := NewID()
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewID()
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("two ids are equal")
	}
	if !strings.HasPrefix(first, "sshk_") || len(first) != len("sshk_")+32 {
		t.Fatalf("id = %q", first)
	}
	if !ValidID(first) {
		t.Fatalf("a generated id is invalid: %q", first)
	}
}

func TestValidIDRefusesAnythingElse(t *testing.T) {
	for _, id := range []string{"", "sshk_", "sshk_xyz", "SSHK_" + strings.Repeat("a", 32), "sshk_" + strings.Repeat("A", 32),
		"sshk_" + strings.Repeat("a", 31), "sshk_" + strings.Repeat("a", 33), "x_" + strings.Repeat("a", 32), "sshk_" + strings.Repeat("a", 31) + "\n"} {
		if ValidID(id) {
			t.Errorf("%q accepted", id)
		}
	}
}
