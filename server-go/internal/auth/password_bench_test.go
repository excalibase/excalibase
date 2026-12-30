package auth

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/testutil"
)

// One sign-in's password check, at whatever cost HashPassword writes today.
func BenchmarkPasswordCheck(b *testing.B) {
	password := testutil.FixturePassword("bench")
	hash, err := HashPassword(context.Background(), password)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if !checkArgon2id(password, hash) {
			b.Fatal("the password did not verify")
		}
	}
}
