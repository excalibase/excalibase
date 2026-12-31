//go:build integration

package postgres

import (
	"context"
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credits"
	"github.com/excalibase/provisioning-poc/internal/dbconn"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/answerlost"
	"github.com/excalibase/provisioning-poc/pkg/vault"
)

// losing is a store whose next statement that contains what loses its answer, and a store that loses none.
func losing(t *testing.T, what string) (*Store, *Store, *answerlost.Relay) {
	t.Helper()
	dsn := platformTemplate.Database(t)
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	r := answerlost.New(t, u.Host, what)
	u.Host = r.Addr
	lossy, err := New(u.String())
	if err != nil {
		t.Fatal(err)
	}
	sound, err := New(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lossy.Close(); _ = sound.Close() })
	return lossy, sound, r
}

func number(t *testing.T, s *Store, q string) (n int) {
	t.Helper()
	if err := s.db.QueryRow(q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func toldLost(t *testing.T, r *answerlost.Relay, err error) {
	t.Helper()
	if text, _ := dbconn.Connection(err); text != dbconn.Lost || r.Lost.Load() != 1 {
		t.Errorf("lost %d answers, told: %v", r.Lost.Load(), err)
	}
}

func TestAuditLineIsSavedOnce(t *testing.T) {
	lossy, sound, r := losing(t, "INSERT INTO audit_log")
	r.Armed.Store(true)
	err := lossy.LogAudit(context.Background(), &domain.AuditEntry{Action: "trial"})
	toldLost(t, r, err)
	if n := number(t, sound, `SELECT count(*) FROM audit_log WHERE action = 'trial'`); n != 1 {
		t.Errorf("%d audit lines", n)
	}
}

func TestARetryIsCountedOnce(t *testing.T) {
	lossy, sound, r := losing(t, "INSERT INTO retry_attempts")
	r.Armed.Store(true)
	toldLost(t, r, lossy.RecordRetryAttempt(context.Background(), "p", time.Now()))
	if n := number(t, sound, `SELECT count(*) FROM retry_attempts`); n != 1 {
		t.Errorf("%d attempts counted", n)
	}
}

// A claim that loses its answer, at the statement or at the commit, has taken its rows once and gives them back.
func TestAClaimWhoseAnswerIsLostTakesNoSecondBatch(t *testing.T) {
	for _, lost := range []string{"UPDATE due_work SET lease_owner", "COMMIT"} {
		t.Run(lost, func(t *testing.T) { claimLosesItsAnswer(t, lost) })
	}
}

func claimLosesItsAnswer(t *testing.T, lost string) {
	lossy, sound, r := losing(t, lost)
	ctx, now := context.Background(), time.Now()
	for _, p := range []string{"a", "b", "c", "d"} {
		if err := sound.SeedDueWork(ctx, storage.DueFunctionTasks, p, now.Add(-time.Second), now); err != nil {
			t.Fatal(err)
		}
	}
	countRowsTaken(t, sound)
	r.Armed.Store(true)
	got, err := lossy.ClaimDueWork(ctx, "me", now, time.Minute, 2, nil)
	toldLost(t, r, err)
	if taken := number(t, sound, `SELECT CASE WHEN is_called THEN last_value ELSE 0 END FROM rows_taken`); taken != 2 {
		t.Errorf("rows were taken %d times, want one batch of 2", taken)
	}
	if held := number(t, sound, `SELECT count(*) FROM due_work WHERE lease_owner IS NOT NULL`); held != 0 || len(got) != 0 {
		t.Errorf("%d rows held, %d of them known to the holder", held, len(got))
	}
}

// countRowsTaken counts every time a row gets a holder, in a sequence: it also counts what was rolled back or given back.
func countRowsTaken(t *testing.T, s *Store) {
	t.Helper()
	for _, q := range []string{
		`CREATE SEQUENCE rows_taken`,
		`CREATE FUNCTION count_taken() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM nextval('rows_taken'); RETURN NEW; END $$`,
		`CREATE TRIGGER count_taken BEFORE UPDATE ON due_work FOR EACH ROW WHEN (NEW.lease_owner IS NOT NULL) EXECUTE FUNCTION count_taken()`,
	} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
}

func TestASignInWhoseAnswerIsLostIsNotCalledInvalid(t *testing.T) {
	lossy, sound, r := losing(t, "DELETE FROM studio_oauth_states WHERE state_hash")
	ctx := context.Background()
	if err := sound.SaveOAuthState(ctx, "h", domain.OAuthState{Provider: "github", CodeVerifier: "v"}, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	r.Armed.Store(true)
	_, err := lossy.ConsumeOAuthState(ctx, "h", time.Now())
	if errors.Is(err, storage.ErrOAuthStateInvalid) {
		t.Error("the winner is told its state is invalid")
	}
	toldLost(t, r, err)
}

func TestAMailClaimWhoseAnswerIsLostIsNotSomebodyElses(t *testing.T) {
	lossy, _, r := losing(t, "INSERT INTO customer_disk_mail_log")
	r.Armed.Store(true)
	won, err := NewCustomerDiskMailLog(lossy).Claim(context.Background(), "alert", "a@b.c")
	if err == nil && !won {
		t.Error("the winner is told somebody else mails: nobody does")
	}
	toldLost(t, r, err)
}

func TestVaultWinnerIsNotToldItLost(t *testing.T) {
	for what, put := range map[string]func(*vault.PostgresStore) (bool, error){
		"INSERT INTO vault_barrier": func(s *vault.PostgresStore) (bool, error) { return s.PutBarrierIfAbsent([]byte("b"), []byte("{}")) },
		"INSERT INTO vault_secrets": func(s *vault.PostgresStore) (bool, error) { return s.PutSecretIfAbsent("p", []byte("{}")) },
	} {
		lossy, _, r := losing(t, what)
		r.Armed.Store(true)
		won, err := put(vault.NewPostgresStore(lossy.db))
		if err == nil && !won {
			t.Error(what, "the winner is told that somebody else was first")
		}
		toldLost(t, r, err)
	}
}

func TestMoneyIsMovedOnce(t *testing.T) {
	for _, what := range []string{"INSERT INTO credit_entries", "COMMIT"} {
		lossy, sound, r := losing(t, what)
		org := creditPerson(t, sound, "money")
		give := func() error {
			_, err := lossy.AdjustCredit(context.Background(), credits.Adjustment{OrgID: org, Amount: credits.FromDollars(5), Actor: "a", Reason: "a reason that is long enough",
				IdempotencyKey: "k", Audit: credits.AuditRecord{UserID: "a", Action: "admin.credit_adjust", Resource: "org", Details: "d"}}, creditsNow)
			return err
		}
		r.Armed.Store(true)
		toldLost(t, r, give())
		if err := give(); err != nil {
			t.Errorf("%s: asked again: %v", what, err)
		}
		if n := number(t, sound, `SELECT count(*) FROM credit_entries WHERE kind = 'grant_admin'`); n != 1 {
			t.Errorf("%s: %d entries", what, n)
		}
		account, err := sound.CreditAccount(context.Background(), org)
		if err != nil || account.Balance != credits.FromDollars(5) {
			t.Errorf("%s: balance %v %v", what, account.Balance, err)
		}
	}
}
