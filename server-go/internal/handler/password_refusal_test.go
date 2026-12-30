package handler

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/crypto/argon2"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

// hashedAt is password as a release with these settings stored it.
func hashedAt(password string, memory, passes uint32, threads uint8) string {
	salt := []byte("sixteen-byte-slt")
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s", memory, passes, threads, base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(argon2.IDKey([]byte(password), salt, passes, memory, threads, 32)))
}

// Every refused sign-in does the work of both costs, seen in the memory argon2
// takes: 64 MiB for the former cost and 19 MiB for today's.
func TestEveryRefusedSignInDoesTheWorkOfBothCosts(t *testing.T) {
	current := hashedAt(testutil.FixturePassword("current"), 19*1024, 2, 1)
	cases := map[string]func(w *renewWorld, u *domain.User){
		"old hash":            func(*renewWorld, *domain.User) {},
		"current hash":        func(_ *renewWorld, u *domain.User) { u.PasswordHash = current },
		"unknown name":        func(w *renewWorld, _ *domain.User) { w.name = testutil.FixtureToken("nobody") },
		"broken hash":         func(_ *renewWorld, u *domain.User) { u.PasswordHash = "$argon2id$broken" },
		"switched off":        func(_ *renewWorld, u *domain.User) { u.Active = false },
		"without a password":  func(_ *renewWorld, u *domain.User) { u.PasswordHash = "" },
		"service account":     func(_ *renewWorld, u *domain.User) { u.Kind = domain.UserKindService },
		"huge wrong password": func(w *renewWorld, _ *domain.User) { w.password = strings.Repeat("a", 1<<20) },
	}
	for name, arrange := range cases {
		t.Run(name, func(t *testing.T) {
			w := newRenewWorld(t)
			w.users.users["u1"].PasswordHash = hashedAt(w.password, 64*1024, 3, 4)
			arrange(w, w.users.users["u1"])
			name := w.name
			w.name = testutil.FixtureToken("warm")
			w.signIn("warm") // the hash for unknown names is made once
			w.name = name

			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			rec := w.signIn(w.password + "x")
			runtime.ReadMemStats(&after)

			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("code %d %s", rec.Code, rec.Body.String())
			}
			spent := (after.TotalAlloc - before.TotalAlloc) >> 20
			if spent < 83 || spent > 95 {
				t.Fatalf("a refusal took %d MiB, want both costs (83 MiB)", spent)
			}
		})
	}
}

type secondStepOn struct{}

func (secondStepOn) Challenge(context.Context, http.ResponseWriter, string) (string, bool, error) {
	return "challenge", true, nil
}
func (secondStepOn) Forget(context.Context, string) error { return nil }

// The password is known only at this first step, so an account with the second
// step on has to be renewed here.
func TestSignInRenewsAnAccountWithTheSecondStepOn(t *testing.T) {
	w := newRenewWorld(t)
	w.handler.SetStudioMFA(secondStepOn{})
	rec := w.signIn(w.password)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"mfaRequired":true`) {
		t.Fatalf("want the second step: %d %s", rec.Code, rec.Body.String())
	}
	if stored := w.users.stored(); w.users.written() != 1 || auth.NeedsRehash(stored) || !auth.CheckPassword(w.password, stored) {
		t.Fatalf("writes=%d stored %.40s", w.users.written(), stored)
	}
}
