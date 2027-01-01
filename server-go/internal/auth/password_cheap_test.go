package auth

import (
	"context"
	"os/exec"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/testutil"
	"golang.org/x/crypto/argon2"
)

// memoryAsked records the memory, in KiB, each key derivation really runs with.
func memoryAsked(t *testing.T) *[]uint32 {
	t.Helper()
	asked := &[]uint32{}
	derive := runArgon2
	runArgon2 = func(password, salt []byte, time, memory uint32, threads uint8, keyLen uint32) []byte {
		*asked = append(*asked, memory)
		return derive(password, salt, time, memory, threads, keyLen)
	}
	t.Cleanup(func() { runArgon2 = derive })
	return asked
}

func hashAndCheck(t *testing.T) {
	t.Helper()
	ctx, password := context.Background(), testutil.FixturePassword("cheap")
	hash, err := HashPassword(ctx, password)
	if err != nil {
		t.Fatal(err)
	}
	if NeedsRehash(hash) {
		t.Errorf("%s: a hash of today's kind asks to be written again", hash)
	}
	for tried, want := range map[string]bool{password: true, "wrong": false} {
		if ok, err := VerifyPassword(ctx, tried, hash, ""); err != nil || ok != want {
			t.Errorf("%q: got %v %v, want %v", tried, ok, err, want)
		}
	}
}

func TestCheapPasswordsForTestsDoLittleWorkAndStillCheck(t *testing.T) {
	asked := memoryAsked(t)
	restore := CheapPasswordsForTests()
	hashAndCheck(t)
	if ok := CheckPassword("p", testutil.FixtureVerifiableHash("p")); !ok {
		t.Error("a fixture hash no longer verifies")
	}
	for _, memory := range *asked {
		if memory > cheapMemory {
			t.Fatalf("a derivation asked for %d KiB while passwords are cheap", memory)
		}
	}
	restore()

	*asked = nil
	hashAndCheck(t)
	if len(*asked) == 0 || (*asked)[0] != argon2Memory {
		t.Errorf("after restore a hash runs with %v KiB, want %d first", *asked, argon2Memory)
	}
}

func TestCheapPasswordsAreTheSameKeyOnlyUntilRestored(t *testing.T) {
	salt := make([]byte, argon2SaltLen)
	want := argon2.IDKey([]byte("p"), salt, argon2Time, argon2Memory, argon2Threads, argon2KeyLen)
	restore := CheapPasswordsForTests()
	inner := CheapPasswordsForTests()
	inner()
	cheap := idKey([]byte("p"), salt, argon2Time, argon2Memory, argon2Threads, argon2KeyLen)
	restore()
	if string(cheap) == string(want) {
		t.Error("an inner restore ended the outer one")
	}
	if got := idKey([]byte("p"), salt, argon2Time, argon2Memory, argon2Threads, argon2KeyLen); string(got) != string(want) {
		t.Error("after restore the key is not the production one")
	}
}

// The one thing that keeps cheap hashing out of a server.
func TestCheapPasswordsAreRefusedOutsideATestBinary(t *testing.T) {
	out, err := exec.Command("go", "run", "./testdata/cheapoutsidetests").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "only a test binary") {
		t.Fatalf("a program that is no test made passwords cheap: %v\n%s", err, out)
	}
}
