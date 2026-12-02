package backfill

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/lib/pq"
)

const (
	postgresLockNotAvailable = "55P03"
	mysqlLockWaitTimeout     = 1205
)

// SQLTarget runs a Plan against a customer database. Every call takes its
// own connection and, for a write, its own transaction with the lock wait
// bounded, so a backfill never holds a lock between batches.
type SQLTarget struct {
	// Open hands out the project's pool for each call, so a pool replaced
	// after a credential rotation is never held across batches.
	Open        func(context.Context) (*sql.DB, error)
	Plan        Plan
	LockTimeout time.Duration
}

// KeyRange reads the first and last key.
func (t SQLTarget) KeyRange(ctx context.Context) (string, string, bool, error) {
	db, err := t.Open(ctx)
	if err != nil {
		return "", "", false, err
	}
	var first, last sql.NullString
	row := db.QueryRowContext(ctx, fmt.Sprintf("SELECT CAST(min(%[1]s) AS CHAR), CAST(max(%[1]s) AS CHAR) FROM %[2]s", t.Plan.quote(t.Plan.Key), t.Plan.table()))
	if t.Plan.Dialect == Postgres {
		row = db.QueryRowContext(ctx, fmt.Sprintf("SELECT min(%[1]s)::text, max(%[1]s)::text FROM %[2]s", t.Plan.quote(t.Plan.Key), t.Plan.table()))
	}
	if err := row.Scan(&first, &last); err != nil {
		return "", "", false, fmt.Errorf("read the key range: %w", err)
	}
	return first.String, last.String, first.Valid && last.Valid, nil
}

// NextBound finds the key a batch ends at.
func (t SQLTarget) NextBound(ctx context.Context, last string, hasLast bool, end string) (string, bool, error) {
	db, err := t.Open(ctx)
	if err != nil {
		return "", false, err
	}
	var bound sql.NullString
	err = db.QueryRowContext(ctx, t.boundSQL(hasLast), t.args(last, hasLast, end)...).Scan(&bound)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return bound.String, bound.Valid, nil
}

// boundSQL reads the key as text so uuid and integer keys travel alike.
func (t SQLTarget) boundSQL(hasLast bool) string {
	key := t.Plan.quote(t.Plan.Key)
	cast := key + "::text"
	if t.Plan.Dialect == MySQL {
		cast = "CAST(" + key + " AS CHAR)"
	}
	return fmt.Sprintf("SELECT %s FROM %s WHERE %s ORDER BY %s LIMIT 1 OFFSET %d",
		cast, t.Plan.table(), t.Plan.keyRange(hasLast), key, t.Plan.BatchSize-1)
}

// Apply runs the statement over (last, bound] in one transaction on its own
// connection, whose lock wait settings are put back before it is returned.
func (t SQLTarget) Apply(ctx context.Context, last string, hasLast bool, bound string) (int64, error) {
	db, err := t.Open(ctx)
	if err != nil {
		return 0, err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	if t.Plan.Dialect == MySQL {
		if err := t.setMySQLLockWait(ctx, conn); err != nil {
			return 0, err
		}
		defer t.resetMySQLLockWait(conn)
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if t.Plan.Dialect == Postgres {
		lock := fmt.Sprintf("SET LOCAL lock_timeout = %d", max(1, t.LockTimeout.Milliseconds()))
		if _, err := tx.ExecContext(ctx, lock); err != nil {
			return 0, fmt.Errorf("bound the lock wait: %w", err)
		}
	}
	result, err := tx.ExecContext(ctx, t.Plan.UpdateSQL(hasLast), t.args(last, hasLast, bound)...)
	if err != nil {
		return 0, err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	return rows, tx.Commit()
}

func (t SQLTarget) setMySQLLockWait(ctx context.Context, conn *sql.Conn) error {
	seconds := max(1, int64(t.LockTimeout/time.Second))
	for _, variable := range []string{"innodb_lock_wait_timeout", "lock_wait_timeout"} {
		if _, err := conn.ExecContext(ctx, fmt.Sprintf("SET SESSION %s = %d", variable, seconds)); err != nil {
			return fmt.Errorf("bound the lock wait: %w", err)
		}
	}
	return nil
}

// resetMySQLLockWait drops the connection when it cannot be put back, so a
// short wait never reaches the next user of the pool.
func (t SQLTarget) resetMySQLLockWait(conn *sql.Conn) {
	for _, variable := range []string{"innodb_lock_wait_timeout", "lock_wait_timeout"} {
		if _, err := conn.ExecContext(context.Background(), "SET SESSION "+variable+" = DEFAULT"); err != nil {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			return
		}
	}
}

func (t SQLTarget) args(last string, hasLast bool, bound string) []any {
	if hasLast {
		return []any{last, bound}
	}
	return []any{bound}
}

// IsLockTimeout is the database giving up waiting for a lock.
func (t SQLTarget) IsLockTimeout(err error) bool {
	var pgError *pq.Error
	if errors.As(err, &pgError) {
		return pgError.Code == postgresLockNotAvailable
	}
	var myError *mysql.MySQLError
	return errors.As(err, &myError) && myError.Number == mysqlLockWaitTimeout
}
