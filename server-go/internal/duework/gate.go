package duework

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// ErrDatabaseIsOlder stops the queue: the platform database is older than what was done outside (it was restored from a
// backup, or a copy without the last saves took over), so its open rows may be work that is long done or taken back.
var ErrDatabaseIsOlder = errors.New("the platform database is older than the work done: the queue waits for staff")

// Witness keeps the highest number outside the platform database.
type Witness interface {
	Seen(ctx context.Context) (int64, error)
	Raise(ctx context.Context, number int64) error
}

// WitnessMissing is what Seen answers when there is no note outside.
const WitnessMissing = -1

// Gate lets no row be claimed while the database is older than the witness.
type Gate struct {
	Store   storage.RouteStore
	Witness Witness
}

// Older says whether the database may lack the last work done: nothing that removes or replaces may run then.
func (g *Gate) Older(ctx context.Context) (bool, error) {
	err := g.Open(ctx)
	if errors.Is(err, ErrDatabaseIsOlder) {
		return true, nil
	}
	return false, err
}

// Open compares and notes; it is asked before each claim and again before a claimed job runs.
func (g *Gate) Open(ctx context.Context) error {
	// The witness first: another server may claim between the two reads.
	seen, err := g.Witness.Seen(ctx)
	if err != nil {
		return fmt.Errorf("read the witness: %w", err)
	}
	last, noted, err := g.Store.Numbers(ctx)
	if err == nil && seen == WitnessMissing {
		if noted == 0 {
			// The first start ever. The note is made before anything is counted, so later on "missing" always means lost.
			if err := g.Witness.Raise(ctx, 0); err != nil {
				return err
			}
		}
		// Another server may have made it since.
		if seen, err = g.Witness.Seen(ctx); err != nil {
			return fmt.Errorf("read the witness: %w", err)
		}
		if seen != WitnessMissing {
			last, noted, err = g.Store.Numbers(ctx)
		}
	}
	switch {
	case err != nil:
		return err
	case seen == WitnessMissing:
		return fmt.Errorf("%w (the note outside is missing)", ErrDatabaseIsOlder)
	case noted < seen:
		return fmt.Errorf("%w (%d, seen %d)", ErrDatabaseIsOlder, noted, seen)
	case last > seen:
		// Here first: the note outside may never be ahead of ours while all is well.
		if err := g.Store.NoteNumber(ctx, last); err != nil {
			return err
		}
		return g.Witness.Raise(ctx, last)
	}
	return nil
}

// Accept is the staff's click after looking at the open rows: the queue goes on, with numbers higher than any shown.
// Nobody knows the highest one when the note is lost, so the count goes on from the clock (milliseconds since 1970, far
// above what claims can count up to); after a second restore that is higher again.
func (g *Gate) Accept(ctx context.Context) error {
	if err := g.Store.Accepted(ctx); err != nil {
		return err
	}
	return g.NoteAccepted(ctx)
}

// NoteAccepted writes the note outside again after an accept. Until it is there the queue stops again at its next look.
func (g *Gate) NoteAccepted(ctx context.Context) error {
	_, noted, err := g.Store.Numbers(ctx)
	if err != nil {
		return err
	}
	return g.Witness.Raise(ctx, noted)
}

// Click saves a customer's click and notes its number outside before the customer reads the answer. Otherwise a crash of our
// database right after "your delete was taken back" could bring the delete back, and nobody would notice. When the note
// cannot be written now, the click stands all the same: the next look of any server, within seconds, notes it.
func (g *Gate) Click(ctx context.Context, db *sql.DB, work func(tx *sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("save the click: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := work(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("save the click: %w", err)
	}
	noteCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := g.Open(noteCtx); err != nil && !errors.Is(err, ErrDatabaseIsOlder) {
		log.Printf("the number of a click is not noted outside yet: %v", err)
	}
	return nil
}
