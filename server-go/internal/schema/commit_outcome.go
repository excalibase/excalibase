package schema

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/lib/pq"
)

// CommitUnknownError is a COMMIT that got no answer: the database may or may not have applied the transaction.
type CommitUnknownError struct {
	Cause       error
	Transaction TransactionRef
}

func (e *CommitUnknownError) Error() string {
	return "the database did not answer COMMIT: " + e.Cause.Error()
}

func (e *CommitUnknownError) Unwrap() error { return e.Cause }

// CommitRolledBackError is a COMMIT that got no answer, of a transaction the database then said it rolled back.
type CommitRolledBackError struct{ Cause error }

func (e *CommitRolledBackError) Error() string {
	return "the transaction was rolled back: " + e.Cause.Error()
}

func (e *CommitRolledBackError) Unwrap() error { return e.Cause }

// TransactionRef names a transaction after its connection is gone: its id, and the database and history the id
// belongs to. The same id means another transaction in another cluster, after a restore or on a promoted standby, so
// Database is the cluster's system identifier, the timeline it writes and the database's oid: a restore or a
// promotion starts a new timeline, a dump and reload gives another cluster or oid.
type TransactionRef struct{ ID, Database string }

// TransactionOutcome is what the database says happened to a transaction.
type TransactionOutcome int

const (
	// TransactionUnknown is also the answer when the database cannot be asked.
	TransactionUnknown TransactionOutcome = iota
	TransactionCommitted
	TransactionAborted
)

// transactionRefSQL reads the running transaction's TransactionRef.
const transactionRefSQL = `SELECT /* excalibase:platform */ pg_catalog.pg_current_xact_id()::text,
	(SELECT system_identifier FROM pg_catalog.pg_control_system())::text || '/' ||
	pg_catalog.substr(pg_catalog.pg_walfile_name(pg_catalog.pg_current_wal_lsn()), 1, 8) || '/' ||
	(SELECT oid FROM pg_catalog.pg_database WHERE datname = pg_catalog.current_database())::text`

// transactionStatusSQL answers NULL for another database or history than $2, without asking about the id there, and
// for an id too old to be remembered.
const transactionStatusSQL = `SELECT /* excalibase:platform */ CASE WHEN
	(SELECT system_identifier FROM pg_catalog.pg_control_system())::text || '/' ||
	pg_catalog.substr(pg_catalog.pg_walfile_name(pg_catalog.pg_current_wal_lsn()), 1, 8) || '/' ||
	(SELECT oid FROM pg_catalog.pg_database WHERE datname = pg_catalog.current_database())::text = $2
	THEN pg_catalog.pg_xact_status($1::text::xid8) END`

// A commit whose answer was lost may still be running, or its server restarting, so the question is put a few times.
const (
	outcomeTries   = 4
	outcomePause   = 500 * time.Millisecond
	outcomeTimeout = 5 * time.Second
)

// AskTransaction asks on a new connection what happened to the transaction. It does not stop with ctx, which has
// often ended by the time the answer matters.
func AskTransaction(ctx context.Context, db *sql.DB, ref TransactionRef) TransactionOutcome {
	if ref.ID == "" {
		return TransactionUnknown
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), outcomeTimeout)
	defer cancel()
	for try := 1; ; try++ {
		var status sql.NullString
		err := db.QueryRowContext(ctx, transactionStatusSQL, ref.ID, ref.Database).Scan(&status)
		switch {
		case err == nil && status.String == "committed":
			return TransactionCommitted
		case err == nil && status.String == "aborted":
			return TransactionAborted
		case err == nil && !status.Valid, try >= outcomeTries:
			if err != nil {
				log.Printf("WARN: transaction %s: its outcome could not be read: %v", ref.ID, err)
			}
			return TransactionUnknown
		}
		if !sleepBackoff(ctx, outcomePause) {
			return TransactionUnknown
		}
	}
}

// SavingBeforeCommit is the policy that hands the transaction's ref to save before an atomic script's COMMIT is sent,
// so that whoever outlives this process can still ask the database. When save fails, COMMIT is not sent.
func (p LockPolicy) SavingBeforeCommit(save func(context.Context, TransactionRef) error) LockPolicy {
	p.beforeCommit = save
	return p
}

// commitTx commits, and marks an error that leaves the outcome unknown with what names the transaction. The id is
// read first: after a lost answer there is no connection left to read it from.
func commitTx(ctx context.Context, tx *sql.Tx, save func(context.Context, TransactionRef) error) error {
	var ref TransactionRef
	if err := tx.QueryRowContext(ctx, transactionRefSQL).Scan(&ref.ID, &ref.Database); err != nil {
		return fmt.Errorf("read the transaction id before COMMIT: %w", err)
	}
	if save != nil {
		if err := save(ctx, ref); err != nil {
			return err
		}
	}
	err := commitOutcome(tx.Commit())
	var unknown *CommitUnknownError
	if errors.As(err, &unknown) {
		unknown.Transaction = ref
	}
	return err
}

// settleCommit is a lost answer to COMMIT once the database has been asked: nil when it committed.
func (p LockPolicy) settleCommit(ctx context.Context, db *sql.DB, lost *CommitUnknownError) error {
	if p.askOn != nil {
		own, err := p.askOn()
		if err != nil {
			log.Printf("WARN: transaction %s: no connection to ask about it: %v", lost.Transaction.ID, err)
			return lost
		}
		defer own.Close()
		db = own
	}
	switch AskTransaction(ctx, db, lost.Transaction) {
	case TransactionCommitted:
		return nil
	case TransactionAborted:
		return &CommitRolledBackError{Cause: lost.Cause}
	}
	return lost
}

// SQLSTATE 08007 and 40003: the server cannot say whether the transaction or the statement completed.
const (
	transactionResolutionUnknown = "08007"
	statementCompletionUnknown   = "40003"
)

// commitOutcome is what tx.Commit returned, marked when it leaves the outcome unknown. A commit database/sql never
// sent (the context had ended, or it had rolled the transaction back) and one the server refused applied nothing.
func commitOutcome(err error) error {
	var refusal *pq.Error
	switch {
	case err == nil, errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded),
		errors.Is(err, sql.ErrTxDone), errors.Is(err, pq.ErrInFailedTransaction):
		return err
	case errors.As(err, &refusal) && refusal.Code != transactionResolutionUnknown && refusal.Code != statementCompletionUnknown:
		return err
	}
	return &CommitUnknownError{Cause: err}
}
