package schema

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/testutil/fakesql"
)

// EXC-1297: the transaction is handed over before COMMIT is sent, and COMMIT is not sent when that fails.
func TestExecPostgresAtomic_TheTransactionIsSavedBeforeCommit(t *testing.T) {
	for name, saveFails := range map[string]error{"saved": nil, "not saved": errors.New("platform database down")} {
		t.Run(name, func(t *testing.T) { requireSaveBeforeCommit(t, saveFails) })
	}
}

func requireSaveBeforeCommit(t *testing.T, saveFails error) {
	t.Helper()
	server := &fakesql.DB{Query: answering(nil)}
	db := server.Open()
	defer db.Close()
	var saved TransactionRef
	committedFirst := false
	policy := LockPolicy{}.SavingBeforeCommit(func(_ context.Context, ref TransactionRef) error {
		saved, committedFirst = ref, server.Sent(fakesql.Commit)
		return saveFails
	})

	_, err := policy.ExecPostgresAtomic(context.Background(), db, "SELECT 1")

	if !errors.Is(err, saveFails) {
		t.Errorf("err = %v", err)
	}
	if saved.ID != "742" || saved.Database == "" {
		t.Errorf("saved %+v", saved)
	}
	if committedFirst || server.Sent(fakesql.Commit) != (saveFails == nil) {
		t.Errorf("COMMIT before the save = %v, sent = %v", committedFirst, server.Sent(fakesql.Commit))
	}
}
