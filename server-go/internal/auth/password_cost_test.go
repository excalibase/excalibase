package auth

import (
	"context"
	"encoding/base64"
	"fmt"
	"testing"

	"golang.org/x/crypto/argon2"

	"github.com/excalibase/provisioning-poc/internal/testutil"
)

// hashAtCost writes password the way an earlier release did.
func hashAtCost(password string, memory, passes uint32, threads uint8) string {
	salt := []byte("sixteen-byte-slt")
	key := argon2.IDKey([]byte(password), salt, passes, memory, threads, 32)
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s", memory, passes, threads,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key))
}

func TestAHashFromTheFormerCostStillVerifiesAndAsksForRenewal(t *testing.T) {
	password := testutil.FixturePassword("former-cost")
	former := hashAtCost(password, 64*1024, 3, 4)

	if !CheckPassword(password, former) {
		t.Fatal("a password stored at the former cost no longer signs in")
	}
	if CheckPassword(password+"x", former) {
		t.Fatal("a wrong password verified against the former cost")
	}
	if !NeedsRehash(former) {
		t.Fatal("a hash at the former cost is not marked for renewal")
	}
	current, err := HashPassword(context.Background(), password)
	if err != nil {
		t.Fatal(err)
	}
	if NeedsRehash(current) || !CheckPassword(password, current) {
		t.Fatalf("a hash written now must verify and stay as it is: %.40s", current)
	}
}

// Nothing here may panic or be computed: the gate is sized for the costliest
// hash this service ever wrote.
func TestABrokenOrOversizedStoredHashIsRefused(t *testing.T) {
	salt, key := base64.RawStdEncoding.EncodeToString([]byte("sixteen-byte-slt")), base64.RawStdEncoding.EncodeToString(make([]byte, 32))
	at := func(params, key string) string { return "$argon2id$v=19$" + params + "$" + salt + "$" + key }
	cases := map[string]string{
		"empty":           "",
		"not argon2id":    "$2a$10$IevCHEIm2tE4uQg50oah3eZsCPQ0qsaHOrchTH1uMLn9/cMFwlt52",
		"cut off":         "$argon2id$v=19$m=19456,t=2,p=1$" + salt,
		"no passes":       at("m=19456,t=0,p=1", key),
		"no threads":      at("m=19456,t=2,p=0", key),
		"no key":          at("m=19456,t=2,p=1", ""),
		"key too long":    at("m=19456,t=2,p=1", base64.RawStdEncoding.EncodeToString(make([]byte, 65))),
		"more memory":     at("m=65537,t=2,p=1", key),
		"huge memory":     at("m=4294967295,t=2,p=1", key),
		"more passes":     at("m=19456,t=4000000000,p=1", key),
		"more threads":    at("m=19456,t=2,p=255", key),
		"unreadable salt": "$argon2id$v=19$m=19456,t=2,p=1$!!$" + key,
	}
	for name, encoded := range cases {
		t.Run(name, func(t *testing.T) {
			if ok, err := VerifyPassword(context.Background(), "any", encoded, ""); ok || err != nil {
				t.Fatalf("ok=%v err=%v, want a plain refusal", ok, err)
			}
		})
	}
}

// Old hashes still take 64 MiB a run, so the number of places must not grow
// with the cheaper cost: all of them busy with old hashes stays inside the share.
func TestOldHashesAtOnceStayInsideTheMemoryShare(t *testing.T) {
	const formerRunBytes = 64 << 20
	for _, limit := range []uint64{256 << 20, 1 << 30, 4 << 30} {
		slots := uint64(gateSlots(limit, 128))
		if held := slots * formerRunBytes; held > limit*gateMemoryPercent/100 && slots > 1 {
			t.Errorf("limit %d MiB: %d places hold %d MiB of old hashes", limit>>20, slots, held>>20)
		}
	}
}
