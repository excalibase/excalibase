// Package credgen ties every credential a Studio account makes to the
// account's credential generation (EXC-988). A new password, and an undo of a
// change of address, bump the generation in the commit that makes the change;
// a request that authenticated before the bump can no longer make one.
package credgen

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

var (
	// ErrStale is a credential whose maker's generation moved on since the request authenticated.
	ErrStale = errors.New("the account's credentials were reset; sign in again")
	// ErrUnstamped is a credential made in a request that carries no generation for its maker.
	ErrUnstamped = errors.New("no credential generation for the maker of this credential")
)

// holdSQL waits for an undo in flight: FOR SHARE conflicts with the undo's
// update of the user row, so the check reads the generation the undo commits. It queues for the account first
// (TakeTurn), so writes and an undo come in the order they were asked.
const holdSQL = `SELECT 1 FROM users WHERE id = $1 AND credential_generation = $2
	AND (SELECT pg_advisory_xact_lock_shared(1668441444, hashtext($1))) IS NOT NULL FOR SHARE`

// turnSQL takes the account for the one write that waits in TakeTurn. The space is "cred" in ASCII.
const turnSQL = `SELECT pg_advisory_xact_lock(1668441444, hashtext($1))`

// TakeTurn waits for the writes that hold the account now; later ones come after this transaction. An undo of a change
// of address calls it right before it updates the user row.
func TakeTurn(ctx context.Context, tx *sql.Tx, userID string) error {
	if _, err := tx.ExecContext(ctx, turnSQL, userID); err != nil {
		return fmt.Errorf("take the account's turn: %w", err)
	}
	return nil
}

// holdKeySQL is holdSQL for a service account: FOR SHARE conflicts with the undo's
// revoke of the key, so the check reads whether the undo left it active.
const holdKeySQL = `SELECT 1 FROM service_account_keys WHERE key_id = $1 AND status = 'active' FOR SHARE`

// holdSignInSQL is the same for the token a request signed in with, when a person made it for the account: FOR SHARE
// conflicts with the undo's delete of that token, so a write made through it either finishes first, and the undo
// takes it by its root maker, or finds the token gone.
const holdSignInSQL = `SELECT 1 FROM access_tokens WHERE token_hash = $1 FOR SHARE`

type stampKey struct{}

type uncheckedKey struct{}

// Unchecked lets tests of other stores make credentials without a request: Hold
// takes the maker's row lock, in the same order as ever, and compares nothing.
// TestOnlyTestsSkipTheCheck keeps it out of every file a binary is built from.
func Unchecked(ctx context.Context) context.Context {
	return context.WithValue(ctx, uncheckedKey{}, true)
}

// stamp is one account's generation as the request read it, or for a service
// account the key it signed in with; stamps chain, newest first.
type stamp struct {
	userID     string
	generation int64
	keyID      string
	next       *stamp
}

// With records the generation userID held when the request authenticated it.
func With(ctx context.Context, userID string, generation int64) context.Context {
	next, _ := ctx.Value(stampKey{}).(*stamp)
	return context.WithValue(ctx, stampKey{}, &stamp{userID: userID, generation: generation, next: next})
}

// WithServiceKey records the key a service account (actor) signed in with: what the
// account makes is tied to that key staying active.
func WithServiceKey(ctx context.Context, actor, keyID string) context.Context {
	next, _ := ctx.Value(stampKey{}).(*stamp)
	return context.WithValue(ctx, stampKey{}, &stamp{userID: actor, keyID: keyID, next: next})
}

func find(ctx context.Context, makerID string) *stamp {
	for s, _ := ctx.Value(stampKey{}).(*stamp); s != nil; s = s.next {
		if s.userID == makerID {
			return s
		}
	}
	return nil
}

// Of returns the generation the request read for userID.
func Of(ctx context.Context, userID string) (int64, bool) {
	if s := find(ctx, userID); s != nil && s.keyID == "" {
		return s.generation, true
	}
	return 0, false
}

// KeyOf returns the key the service account actor signed in with.
func KeyOf(ctx context.Context, actor string) (string, bool) {
	if s := find(ctx, actor); s != nil && s.keyID != "" {
		return s.keyID, true
	}
	return "", false
}

// Hold locks the maker's user row in tx and refuses when the request's
// generation for the maker is missing or no longer current. Call it first in
// the transaction that inserts the credential, before any other row lock.
func Hold(ctx context.Context, tx *sql.Tx, makerID string) error {
	if ctx.Value(uncheckedKey{}) != nil {
		return lockOnly(ctx, tx, makerID)
	}
	if keyID, ok := KeyOf(ctx, makerID); ok {
		if err := holdRow(ctx, tx, holdKeySQL, keyID); err != nil {
			return err
		}
		return HoldSignIn(ctx, tx)
	}
	generation, ok := Of(ctx, makerID)
	if !ok {
		return ErrUnstamped
	}
	if err := HoldAt(ctx, tx, makerID, generation); err != nil {
		return err
	}
	return HoldSignIn(ctx, tx)
}

// HoldSignIn holds the token the request signed in with when a person made it for the account, and refuses with
// ErrStale when the token is gone. A request that carries no such token holds nothing.
func HoldSignIn(ctx context.Context, tx *sql.Tx) error {
	if ctx.Value(uncheckedKey{}) != nil {
		return nil
	}
	hash, _ := ctx.Value(signInKey{}).(string)
	if maker, _ := ctx.Value(madeByKey{}).(string); hash == "" || maker == "" {
		return nil
	}
	return holdRow(ctx, tx, holdSignInSQL, hash)
}

// WithReplaced records the legacy token a rotation replaces, so the replacement, which carries that token's maker, holds
// it until it commits: an undo that deleted the old token in between leaves the replacement refused.
func WithReplaced(ctx context.Context, tokenHash string) context.Context {
	return context.WithValue(ctx, replacedKey{}, tokenHash)
}

// HoldReplaced holds the token the rotation replaces and refuses with ErrStale when it is gone.
func HoldReplaced(ctx context.Context, tx *sql.Tx) error {
	if ctx.Value(uncheckedKey{}) != nil {
		return nil
	}
	hash, _ := ctx.Value(replacedKey{}).(string)
	if hash == "" {
		return nil
	}
	return holdRow(ctx, tx, holdSignInSQL, hash)
}

// HoldAt is Hold for a generation the caller read itself.
func HoldAt(ctx context.Context, tx *sql.Tx, makerID string, generation int64) error {
	return holdRow(ctx, tx, holdSQL, makerID, generation)
}

const lockMakerSQL = `SELECT 1 FROM users WHERE id = $1 FOR SHARE`

func lockOnly(ctx context.Context, tx *sql.Tx, makerID string) error {
	var held int
	if err := tx.QueryRowContext(ctx, lockMakerSQL, makerID).Scan(&held); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("lock the credential maker: %w", err)
	}
	return nil
}

func holdRow(ctx context.Context, tx *sql.Tx, query string, args ...any) error {
	var held int
	err := tx.QueryRowContext(ctx, query, args...).Scan(&held)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrStale
	}
	if err != nil {
		return fmt.Errorf("hold the credential maker: %w", err)
	}
	return nil
}

// HoldMakers holds the owner of a new credential, then every other account stamped on the request
// (the admin or service key that makes it for someone else), always owner first and then in stamp
// order. A credential made for a service account is refused once the request's own maker was reset.
func HoldMakers(ctx context.Context, tx *sql.Tx, ownerID string) error {
	if err := Hold(ctx, tx, ownerID); err != nil {
		return err
	}
	return HoldCallers(ctx, tx, ownerID)
}

// HoldCallers is HoldMakers without the owner: every other account stamped on the request, in stamp
// order. A path that must take other locks before the owner's row takes these first.
func HoldCallers(ctx context.Context, tx *sql.Tx, ownerID string) error {
	if ctx.Value(uncheckedKey{}) != nil {
		return nil
	}
	seen := map[string]bool{ownerID: true}
	for s, _ := ctx.Value(stampKey{}).(*stamp); s != nil; s = s.next {
		if seen[s.userID] {
			continue
		}
		seen[s.userID] = true
		if err := holdStamp(ctx, tx, s); err != nil {
			return err
		}
	}
	return nil
}

func holdStamp(ctx context.Context, tx *sql.Tx, s *stamp) error {
	if s.keyID != "" {
		return holdRow(ctx, tx, holdKeySQL, s.keyID)
	}
	return HoldAt(ctx, tx, s.userID, s.generation)
}

type madeByKey struct{}

type signInKey struct{}

type replacedKey struct{}

// WithMadeByToken is WithMadeBy for the token the request signed in with: it also records the token's hash, so
// a credential the request makes holds that token until it commits.
func WithMadeByToken(ctx context.Context, maker, tokenHash string) context.Context {
	if maker == "" {
		return ctx
	}
	return context.WithValue(WithMadeBy(ctx, maker), signInKey{}, tokenHash)
}

// MakerTokenOf is the hash of the token the request signed in with, when a person made it; else "".
func MakerTokenOf(ctx context.Context) string {
	hash, _ := ctx.Value(signInKey{}).(string)
	return hash
}

// WithMadeBy records who made the credential the request authenticated with, so a credential
// the request makes for its own account carries the same maker. An empty maker changes nothing.
func WithMadeBy(ctx context.Context, maker string) context.Context {
	if maker == "" {
		return ctx
	}
	return context.WithValue(ctx, madeByKey{}, maker)
}

// WithMadeByIfUnset is WithMadeBy for a credential that replaces another (a rotation): the old
// credential's maker is carried only when the request has no maker of its own for ownerID, so a
// request signed in with a token a person made keeps that person, and another admin rotating
// is the new maker.
func WithMadeByIfUnset(ctx context.Context, ownerID, maker string) context.Context {
	if MakerOf(ctx, ownerID) != "" {
		return ctx
	}
	return WithMadeBy(ctx, maker)
}

// WithoutCaller drops every stamp and the maker the request carried, for a credential that
// answers to nobody but the account it is made for (a sign-in): a stale cookie of another
// account on the same request must not become the maker of the session.
func WithoutCaller(ctx context.Context) context.Context {
	ctx = context.WithValue(ctx, stampKey{}, (*stamp)(nil))
	ctx = context.WithValue(ctx, signInKey{}, "")
	return context.WithValue(ctx, madeByKey{}, "")
}

// MakerOf names who a credential made for ownerID in this request answers to: the root maker, the
// person whose session started the chain. A request signed in with a token someone made carries that
// person, who wins over the account the request acts as; otherwise the newest account stamped on the
// request other than the owner (the admin or service account acting for it), else nobody.
func MakerOf(ctx context.Context, ownerID string) string {
	if maker, _ := ctx.Value(madeByKey{}).(string); maker != "" {
		return maker
	}
	for s, _ := ctx.Value(stampKey{}).(*stamp); s != nil; s = s.next {
		if s.userID != ownerID {
			return s.userID
		}
	}
	return ""
}

// RootMakerOf is who a credential the account actor makes answers to: the person whose token the
// request signed in with, else the actor itself.
func RootMakerOf(ctx context.Context, actor string) string {
	if maker, _ := ctx.Value(madeByKey{}).(string); maker != "" {
		return maker
	}
	return actor
}
