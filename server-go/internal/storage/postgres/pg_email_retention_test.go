package postgres

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/emailhash"
)

func TestAFailedSweepNamesNoAddress(t *testing.T) {
	dbErr := &pq.Error{Code: "23505", Message: "duplicate key", Detail: "Key (claim_kind, claim_value)=(email, ann@gone.example.com) already exists."}
	got := fmt.Errorf("account u1: %w", scrubbedError{stepError{"grant claims", dbErr}}).Error()
	if strings.Contains(got, "ann@") || !strings.Contains(got, "23505") || !strings.Contains(got, "grant claims") {
		t.Fatalf("%q must hold the step, the code and no address", got)
	}
	if !errors.Is(scrubbedError{dbErr}, dbErr) {
		t.Fatal("the cause is lost to errors.Is")
	}
}

func TestHashDetailsSwapsOnlyTheAddressKeys(t *testing.T) {
	hasher, _ := emailhash.New(strings.Repeat("ab", emailhash.MinKeyLen/2))
	out, plain, changed := hashDetails(`{"email":"Ann@X.com","orgsDeleted":["o1"],"note":"ann@x.com stays in a free note"}`, hasher)
	if !changed || len(plain) != 1 || plain[0] != "ann@x.com" {
		t.Fatalf("changed=%v plain=%v", changed, plain)
	}
	if !strings.Contains(out, hasher.Hash("ann@x.com")) || !strings.Contains(out, `"orgsDeleted":["o1"]`) {
		t.Fatalf("%s", out)
	}
	if again, _, changed := hashDetails(out, hasher); changed || again != out {
		t.Fatalf("a hashed row changed again: %s", again)
	}
	for _, text := range []string{"", "not json", `{"projectsScheduled":2}`, `["a@b.c"]`} {
		if got, plain, changed := hashDetails(text, hasher); changed || got != text || plain != nil {
			t.Fatalf("%q was changed to %q", text, got)
		}
	}
}
