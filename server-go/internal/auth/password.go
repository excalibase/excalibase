package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/clientaddr"
	"golang.org/x/crypto/argon2"
)

// OWASP's minimum argon2id configuration (m=19 MiB, t=2, p=1):
// https://cheatsheetseries.owasp.org/cheatsheets/Password_Storage_Cheat_Sheet.html
const (
	argon2Time    = 2
	argon2Memory  = 19 * 1024 // KiB
	argon2Threads = 1
	argon2KeyLen  = 32
	argon2SaltLen = 16
)

// The costliest hash ever written here. Stored hashes of this cost stay valid
// until their owner signs in, so it is the most a check accepts and what the
// gate is sized for.
const (
	maxStoredTime    = 3
	maxStoredMemory  = 64 * 1024 // KiB
	maxStoredThreads = 4
	maxStoredKeyLen  = 64
)

// currentHashPrefix starts every hash written with today's parameters.
var currentHashPrefix = fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$", argon2.Version, argon2Memory, argon2Time, argon2Threads)

// deriveKey is argon2.IDKey; tests wrap it to see the work a check does.
var deriveKey = argon2.IDKey //gitleaks:allow a function, not a key

// NoPasswordHash is a well-formed hash of today's cost that no password matches
// (its key is all zero bytes), checked when there is no account so that answer
// takes as long as a wrong password does.
var NoPasswordHash = currentHashPrefix + "AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

// NeedsRehash reports whether a hash was written with other parameters than
// today's, and so is to be replaced once its password is known.
func NeedsRehash(hash string) bool { return !strings.HasPrefix(hash, currentHashPrefix) }

// HashPassword hashes a password using argon2id.
// It waits its turn in the shared password line, as the address the request came
// from, and returns ErrBusy when it gets none or ctx ends first.
func HashPassword(ctx context.Context, password string) (string, error) {
	var hash string
	var err error
	client := clientaddr.Network(clientaddr.FromContext(ctx))
	if gateErr := runIn(ctx, currentGate(), client, func() { hash, err = hashArgon2id(password) }); gateErr != nil {
		return "", gateErr
	}
	return hash, err
}

func hashArgon2id(password string) (string, error) {
	salt := make([]byte, argon2SaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate salt: %w", err)
	}

	key := argon2.IDKey([]byte(password), salt, argon2Time, argon2Memory, argon2Threads, argon2KeyLen)

	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version,
		argon2Memory, argon2Time, argon2Threads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key),
	), nil
}

// VerifyPassword checks a password against an argon2id hash inside the shared
// password gate. client is the caller's address (IPv6 grouped by /64): one
// client may hold only a share of the gate, whether or not the account exists.
// It returns ErrBusy when no turn comes; a hash that is empty, not
// argon2id, broken or costlier than any written here is simply false.
func VerifyPassword(ctx context.Context, password, hash, client string) (bool, error) {
	var ok bool
	if err := runIn(ctx, currentGate(), client, func() { ok = checkArgon2id(password, hash) }); err != nil {
		return false, err
	}
	return ok, nil
}

// CheckPassword is VerifyPassword for callers that cannot act on a refusal: a
// busy gate reads as a mismatch. Request handlers use VerifyPassword.
func CheckPassword(password, hash string) bool {
	ok, _ := VerifyPassword(context.Background(), password, hash, "")
	return ok
}

type argonCost struct {
	memory, time uint32
	threads      uint8
}

// spendOtherCosts runs whichever of the two costs a refused check has not run.
// Old and current hashes are both in the store, so a refusal that costs less for
// one of them than for an unknown name shows which accounts exist.
func spendOtherCosts(password string, done argonCost) {
	for _, cost := range []argonCost{{maxStoredMemory, maxStoredTime, maxStoredThreads}, {argon2Memory, argon2Time, argon2Threads}} {
		if cost != done {
			deriveKey([]byte(password), make([]byte, argon2SaltLen), cost.time, cost.memory, cost.threads, argon2KeyLen)
		}
	}
}

// checkArgon2id spends both costs on every refusal, whatever is stored.
func checkArgon2id(password, encoded string) (matched bool) {
	var done argonCost
	defer func() {
		if !matched {
			spendOtherCosts(password, done)
		}
	}()

	parts := strings.Split(encoded, "$")
	// $argon2id$v=N$m=N,t=N,p=N$salt$key → 6 parts (first is empty)
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}

	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil {
		return false
	}

	var memory, time uint32
	var threads uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &time, &threads); err != nil {
		return false
	}
	if time < 1 || time > maxStoredTime || threads < 1 || threads > maxStoredThreads || memory > maxStoredMemory {
		return false
	}

	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return false
	}

	expectedKey, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(expectedKey) == 0 || len(expectedKey) > maxStoredKeyLen {
		return false
	}

	key := deriveKey([]byte(password), salt, time, memory, threads, uint32(len(expectedKey)))
	done = argonCost{memory, time, threads}
	return subtle.ConstantTimeCompare(key, expectedKey) == 1
}

// HashPasswordIfIdle is HashPassword for work another sign-in can do just as
// well: ok is false unless a place is free and nobody waits.
func HashPasswordIfIdle(password string) (hash string, ok bool, err error) {
	release, ok := currentGate().TryEnter()
	if !ok {
		return "", false, nil
	}
	defer release()
	hash, err = hashArgon2id(password)
	return hash, true, err
}
