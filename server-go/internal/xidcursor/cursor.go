// Package xidcursor is the one cursor the SSH bastion's pulls share (EXC-966):
// the key list and the address deny-list. A cursor is the xmin of the snapshot
// a pull read, as an xid8 in decimal. Below it every transaction has ended, so
// a row whose transaction took its id early but committed late is never passed
// over; rows at or above it may come again, which is harmless because each row
// is its entry's whole current state.
package xidcursor

import (
	"context"
	"strconv"
)

// Page is one pull's answer. A snapshot replaces the whole copy; otherwise the
// rows are changes to apply in order. Cursor is the next pull's after.
type Page[T any] struct {
	Cursor   string
	Snapshot bool
	Rows     []T
}

// ReadChanges reads the rows stamped from the from watermark on, at most limit,
// and the snapshot's xmin, in one statement.
type ReadChanges[T any] func(ctx context.Context, from string, limit int) (uint64, []T, error)

// ReadSnapshot reads every current row and the snapshot's xmin, in one statement.
type ReadSnapshot[T any] func(ctx context.Context) (uint64, []T, error)

// Pull serves the changes since after, or a snapshot when after is empty, not
// a cursor, ahead of the database (not ours), or more than a page behind.
func Pull[T any](ctx context.Context, after string, page int, changes ReadChanges[T], snapshot ReadSnapshot[T]) (Page[T], error) {
	from, err := strconv.ParseUint(after, 10, 64)
	if err != nil || from == 0 {
		return snapshotPage(ctx, snapshot)
	}
	watermark, rows, err := changes(ctx, strconv.FormatUint(from, 10), page+1)
	if err != nil {
		return Page[T]{}, err
	}
	if from > watermark || len(rows) > page {
		return snapshotPage(ctx, snapshot)
	}
	return Page[T]{Cursor: strconv.FormatUint(watermark, 10), Rows: nonNil(rows)}, nil
}

func snapshotPage[T any](ctx context.Context, snapshot ReadSnapshot[T]) (Page[T], error) {
	watermark, rows, err := snapshot(ctx)
	if err != nil {
		return Page[T]{}, err
	}
	return Page[T]{Cursor: strconv.FormatUint(watermark, 10), Snapshot: true, Rows: nonNil(rows)}, nil
}

func nonNil[T any](rows []T) []T {
	if rows == nil {
		return []T{}
	}
	return rows
}
