package postgres

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

var _ storage.DBIPv6AddressStore = (*Store)(nil)

const errReadUsedIPv6 = "read used database IPv6 addresses: %w"

const (
	// dbIPv6LockSpace serializes IPv6 allocations (EXC-925) in an advisory key
	// space of their own, apart from the port allocator's.
	dbIPv6LockSpace = 925
	dbIPv6LockKey   = 0
)

// GetDatabaseIPv6 reads the project's address. See storage.DBIPv6AddressStore.
func (s *Store) GetDatabaseIPv6(ctx context.Context, projectID string) (netip.Addr, bool, error) {
	return readDBIPv6(ctx, s.db, projectID)
}

// AllocateDatabaseIPv6 takes a free address under the allocation lock, so two
// concurrent picks never see the same address free; the unique index is the
// backstop. See storage.DBIPv6AddressStore.
func (s *Store) AllocateDatabaseIPv6(ctx context.Context, projectID string, ipv6Range domain.DBIPv6Range, quarantine time.Duration) (netip.Addr, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return netip.Addr{}, fmt.Errorf("begin database IPv6 allocation: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after a commit is a no-op

	if err := lockDBIPv6(ctx, tx); err != nil {
		return netip.Addr{}, err
	}
	held, ok, err := readDBIPv6(ctx, tx, projectID)
	if err != nil {
		return netip.Addr{}, err
	}
	if !ok {
		if held, err = pickDBIPv6(ctx, tx, ipv6Range, time.Now().Add(-quarantine)); err != nil {
			return netip.Addr{}, err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO database_ipv6_addresses (project_id, address) VALUES ($1, $2)`, projectID, held.String()); err != nil {
			return netip.Addr{}, fmt.Errorf("record database IPv6 address: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return netip.Addr{}, fmt.Errorf("commit database IPv6 allocation: %w", err)
	}
	return held, nil
}

// ReleaseDatabaseIPv6 moves the address into quarantine in the same
// transaction that frees it. See storage.DBIPv6AddressStore.
func (s *Store) ReleaseDatabaseIPv6(ctx context.Context, projectID string, releasedAt time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin database IPv6 release: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // rollback after a commit is a no-op

	if err := lockDBIPv6(ctx, tx); err != nil {
		return err
	}
	held, ok, err := readDBIPv6(ctx, tx, projectID)
	if err != nil || !ok {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO database_ipv6_quarantine (address, released_at, released_project_id)
VALUES ($1, $2, $3)
ON CONFLICT (address) DO UPDATE SET
    released_at         = EXCLUDED.released_at,
    released_project_id = EXCLUDED.released_project_id`,
		held.String(), releasedAt, projectID); err != nil {
		return fmt.Errorf("quarantine database IPv6 address: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM database_ipv6_addresses WHERE project_id = $1`, projectID); err != nil {
		return fmt.Errorf("free database IPv6 address: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit database IPv6 release: %w", err)
	}
	return nil
}

type queryRower interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func readDBIPv6(ctx context.Context, db queryRower, projectID string) (netip.Addr, bool, error) {
	var text string
	err := db.QueryRowContext(ctx,
		`SELECT host(address) FROM database_ipv6_addresses WHERE project_id = $1`, projectID).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return netip.Addr{}, false, nil
	}
	if err != nil {
		return netip.Addr{}, false, fmt.Errorf("read database IPv6 address: %w", err)
	}
	address, err := netip.ParseAddr(text)
	if err != nil {
		return netip.Addr{}, false, fmt.Errorf("read database IPv6 address: %w", err)
	}
	return address, true, nil
}

// pickDBIPv6 chooses among the pool's addresses that are neither held nor in
// quarantine since notBefore.
func pickDBIPv6(ctx context.Context, tx *sql.Tx, ipv6Range domain.DBIPv6Range, notBefore time.Time) (netip.Addr, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT host(address) FROM database_ipv6_addresses WHERE address <<= $1::cidr
UNION
SELECT host(address) FROM database_ipv6_quarantine WHERE address <<= $1::cidr AND released_at > $2`,
		ipv6Range.Pool().String(), notBefore)
	if err != nil {
		return netip.Addr{}, fmt.Errorf(errReadUsedIPv6, err)
	}
	defer rows.Close()
	used := map[netip.Addr]bool{}
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			return netip.Addr{}, fmt.Errorf(errReadUsedIPv6, err)
		}
		address, err := netip.ParseAddr(text)
		if err != nil {
			return netip.Addr{}, fmt.Errorf("read used database IPv6 address %q: %w", text, err)
		}
		used[address] = true
	}
	if err := rows.Err(); err != nil {
		return netip.Addr{}, fmt.Errorf(errReadUsedIPv6, err)
	}
	return ipv6Range.Pick(used, randomUint64)
}

func randomUint64() uint64 {
	var buf [8]byte
	_, _ = rand.Read(buf[:]) // crypto/rand.Read never fails on supported platforms (Go 1.24+)
	return binary.BigEndian.Uint64(buf[:])
}

func lockDBIPv6(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, dbIPv6LockSpace, dbIPv6LockKey); err != nil {
		return fmt.Errorf("lock database IPv6 addresses: %w", err)
	}
	return nil
}
