//go:build integration

package sitebuilds

import (
	"context"
	"database/sql"
)

// HoldAppPreviewForTest runs holdAppPreview in its own transaction, which it rolls back.
func HoldAppPreviewForTest(ctx context.Context, db *sql.DB, build *Build) (bool, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	return holdAppPreview(ctx, tx, build)
}
