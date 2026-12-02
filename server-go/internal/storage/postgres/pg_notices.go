package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/banner"
)

// noticeLockSpace serialises publishes (EXC-950).
const noticeLockSpace = 950

const (
	activeNoticeSQL = `SELECT id, text, level, COALESCE(link, ''), starts_at, ends_at, created_by, created_at
		FROM studio_notices WHERE starts_at <= $1 AND ends_at > $1 ORDER BY starts_at DESC LIMIT 1`
	recentNoticesSQL = `SELECT id, text, level, COALESCE(link, ''), starts_at, ends_at, created_by, created_at
		FROM studio_notices ORDER BY created_at DESC LIMIT $1`
)

var _ banner.Store = (*Notices)(nil)

// Notices keeps the Studio notice banner's rows (EXC-950) in the platform database.
type Notices struct{ db *sql.DB }

func NewNotices(db *sql.DB) *Notices { return &Notices{db: db} }

func scanNotice(row interface{ Scan(...any) error }) (banner.Notice, error) {
	var n banner.Notice
	err := row.Scan(&n.ID, &n.Text, &n.Level, &n.Link, &n.StartsAt, &n.EndsAt, &n.CreatedBy, &n.CreatedAt)
	return n, err
}

// Publish ends every notice still open (running or scheduled) and stores n, in
// one transaction, so at most one notice is open at a time.
func (s *Notices) Publish(ctx context.Context, n banner.Notice, now time.Time) (banner.Notice, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return banner.Notice{}, fmt.Errorf("begin publish notice: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1::int, 950)`, noticeLockSpace); err != nil {
		return banner.Notice{}, fmt.Errorf("lock notices: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE studio_notices SET ends_at = GREATEST(starts_at, $1) WHERE ends_at > $1`, now); err != nil {
		return banner.Notice{}, fmt.Errorf("end open notices: %w", err)
	}
	var link any
	if n.Link != "" {
		link = n.Link
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO studio_notices (id, text, level, link, starts_at, ends_at, created_by, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		n.ID, n.Text, string(n.Level), link, n.StartsAt, n.EndsAt, n.CreatedBy, n.CreatedAt); err != nil {
		return banner.Notice{}, fmt.Errorf("insert notice: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return banner.Notice{}, fmt.Errorf("commit notice: %w", err)
	}
	return n, nil
}

// End closes one open notice at now, or at its start when it has not started.
func (s *Notices) End(ctx context.Context, id string, now time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE studio_notices SET ends_at = GREATEST(starts_at, $2) WHERE id = $1 AND ends_at > $2`, id, now)
	if err != nil {
		return false, fmt.Errorf("end notice: %w", err)
	}
	changed, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("end notice: %w", err)
	}
	return changed > 0, nil
}

// Active is the newest notice that has started and not ended.
func (s *Notices) Active(ctx context.Context, now time.Time) (*banner.Notice, error) {
	found, err := scanNotice(s.db.QueryRowContext(ctx,
		activeNoticeSQL, now))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read active notice: %w", err)
	}
	return &found, nil
}

// Recent lists the newest notices, running or past.
func (s *Notices) Recent(ctx context.Context, limit int) ([]banner.Notice, error) {
	rows, err := s.db.QueryContext(ctx,
		recentNoticesSQL, limit)
	if err != nil {
		return nil, fmt.Errorf("list notices: %w", err)
	}
	defer rows.Close()
	list := []banner.Notice{}
	for rows.Next() {
		n, err := scanNotice(rows)
		if err != nil {
			return nil, fmt.Errorf("scan notice: %w", err)
		}
		list = append(list, n)
	}
	return list, rows.Err()
}
