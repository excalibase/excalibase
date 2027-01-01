package auth

import (
	"sync/atomic"
	"testing"

	"golang.org/x/crypto/argon2"
)

// cheapMemory is what one derivation asks for, in KiB, while passwords are cheap.
const cheapMemory = 1024

var cheapPasswords atomic.Bool

// runArgon2 is argon2.IDKey; tests wrap it to see the work really asked for.
var runArgon2 = argon2.IDKey //gitleaks:allow a function, not a key

// idKey derives every password key of this package. A hash keeps the cost it
// names; only a test can make the work behind it smaller.
func idKey(password, salt []byte, time, memory uint32, threads uint8, keyLen uint32) []byte {
	if cheapPasswords.Load() && memory > cheapMemory {
		time, memory = 1, cheapMemory
	}
	return runArgon2(password, salt, time, memory, threads, keyLen)
}

// CheapPasswordsForTests makes password work small until the returned function
// is called. A hash made meanwhile verifies only meanwhile. It panics in any
// program that is not a test binary.
func CheapPasswordsForTests() (restore func()) {
	if !testing.Testing() {
		panic("only a test binary may make passwords cheap")
	}
	previous := cheapPasswords.Swap(true)
	return func() { cheapPasswords.Store(previous) }
}
