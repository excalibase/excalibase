//go:build integration

package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A doubled confirm: one turns the step on, the other is refused, and neither
// is aborted by the database.
func TestStudioMFAConfirmedTwiceAtOnceRefusesOneCleanly(t *testing.T) {
	store, id := mfaStore(t)
	ctx := context.Background()
	user, err := store.FindUserByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	asUser := credgen.With(ctx, id, user.CredentialGeneration)
	if err := store.BeginStudioMFA(asUser, id); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`CREATE FUNCTION slow() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_sleep(0.5); RETURN NEW; END $$`,
		`CREATE TRIGGER slow BEFORE UPDATE ON studio_mfa FOR EACH ROW EXECUTE FUNCTION slow()`,
	} {
		if _, err := store.DB().ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}

	results := make(chan error, 2)
	for range 2 {
		go func() { results <- store.ConfirmStudioMFA(asUser, id, 1, []string{"recovery-hash"}, time.Now()) }()
	}
	confirmed := 0
	for range 2 {
		switch err := <-results; {
		case err == nil:
			confirmed++
		case !errors.Is(err, credgen.ErrStale) && !errors.Is(err, storage.ErrStudioMFANotPending):
			t.Error(err)
		}
	}
	if confirmed != 1 {
		t.Fatalf("%d confirmed, want one", confirmed)
	}
}
