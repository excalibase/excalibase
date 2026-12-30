//go:build integration

package main

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"testing"
	"time"

	"golang.org/x/crypto/argon2"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

// An account stored at the former cost signs in through the real route and
// database, gets today's hash, keeps its session and signs in again.
func TestSignInRenewsAHashOfTheFormerCost(t *testing.T) {
	world := newPGWorld(t)
	password := testutil.FixturePassword("former-signin")
	salt := []byte("sixteen-byte-slt")
	former := fmt.Sprintf("$argon2id$v=19$m=65536,t=3,p=4$%s$%s", base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(argon2.IDKey([]byte(password), salt, 3, 64*1024, 4, 32)))
	now := time.Now().UTC()
	if err := world.store.CreateUser(t.Context(), &domain.User{ID: "u-former", Username: "former", Email: "former@example.test",
		PasswordHash: former, Role: "user", Active: true, Kind: domain.UserKindHuman, EmailVerifiedAt: &now}); err != nil {
		t.Fatal(err)
	}
	signIn := func(pass string, want int) {
		world.setup("", http.MethodPost, "/api/auth/login", jsonOf(map[string]string{"username": "former", "password": pass}), want)
	}
	stored := func() string {
		user, err := world.store.FindUserByID(t.Context(), "u-former")
		if err != nil {
			t.Fatal(err)
		}
		return user.PasswordHash
	}

	signIn(password+"x", http.StatusUnauthorized)
	if stored() != former {
		t.Fatal("a wrong password renewed the hash")
	}
	session := world.login("former", password)
	renewed := stored()
	if auth.NeedsRehash(renewed) {
		t.Fatalf("not renewed: %.40s", renewed)
	}
	if code, body := world.call(session, http.MethodGet, "/api/auth/me", ""); session == "" || code != http.StatusOK {
		t.Fatalf("the session from the renewing sign-in: %d %s", code, body)
	}
	signIn(password, http.StatusOK)
	if stored() != renewed {
		t.Fatal("a current hash was written again")
	}
}
