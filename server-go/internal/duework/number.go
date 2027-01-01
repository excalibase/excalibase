package duework

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// sqlDialect is how a database keeps one session at a time and cuts another off.
type sqlDialect struct {
	holder, take, cut, read, write string
	// pin takes the customer's own settings for the database off this session: whose rights it has, what it finds, how
	// long it may take. What would end the session before its first statement the caller overrules as it connects.
	pin string
	// there says whether our table exists; make creates it, under the lock, in a database that is older than the number.
	there string
	make  []string
}

// errEnd makes database/sql drop the session.
var errEnd = driver.ErrBadConn

// The table belongs to the platform's own login in a database's own schema; customers have no right on it.
var (
	// Postgres: a customer may create schemas, functions and settings in its database, and could have been here first. So
	// nothing of its own is ever called or written: only pg_catalog is searched, and only a table counts whose owner, and
	// whose schema's owner, is our login or another superuser. The big half of the key is one nobody picks by chance: an
	// honest app may lock its own row 1479.
	Postgres = sqlDialect{
		pin: `SET ROLE NONE; SET search_path = pg_catalog, pg_temp; SET default_transaction_read_only = off; SET synchronous_commit = on;
			SELECT set_config(s.name, '0', false) FROM pg_settings s WHERE s.name IN ('statement_timeout', 'lock_timeout', 'idle_session_timeout', 'idle_in_transaction_session_timeout', 'transaction_timeout')`,
		there: `SELECT count(*) FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			JOIN pg_catalog.pg_roles t ON t.oid = c.relowner JOIN pg_catalog.pg_roles s ON s.oid = n.nspowner
			WHERE n.nspname = 'excalibase_claim' AND c.relname = 'shown' AND c.relkind = 'r'
			AND (t.rolsuper OR t.rolname = current_user) AND (s.rolsuper OR s.rolname = current_user)`,
		make: []string{`DO $$ BEGIN
			IF to_regnamespace('excalibase_claim') IS NOT NULL THEN
				EXECUTE format('ALTER SCHEMA excalibase_claim RENAME TO %I', 'excalibase_quarantine_claim_' || replace(gen_random_uuid()::text, '-', ''));
			END IF;
			CREATE SCHEMA excalibase_claim;
			CREATE TABLE excalibase_claim.shown (one INT PRIMARY KEY, number BIGINT NOT NULL);
		END $$`},
		holder: `SELECT COALESCE((SELECT pid FROM pg_locks WHERE locktype = 'advisory' AND classid = 1163412808 AND objid = 1479 AND objsubid = 1 AND granted AND database = (SELECT oid FROM pg_database WHERE datname = current_database()) LIMIT 1), 0)`,
		take:   `SELECT CASE WHEN pg_try_advisory_lock((1163412808::bigint << 32) | 1479) THEN 1 ELSE 0 END`,
		cut:    `SELECT pg_terminate_backend($1)`,
		read:   `SELECT COALESCE(max(number), 0) FROM excalibase_claim.shown`,
		write:  `INSERT INTO excalibase_claim.shown VALUES (1, $1) ON CONFLICT (one) DO UPDATE SET number = EXCLUDED.number`,
	}
	// MySQL: the customers' logins have rights in their project's database only, so none of them can make this one.
	MySQL = sqlDialect{
		there: `SELECT count(*) FROM information_schema.tables WHERE table_schema = 'excalibase_claim' AND table_name = 'shown'`,
		make: []string{`CREATE DATABASE IF NOT EXISTS excalibase_claim`,
			`CREATE TABLE IF NOT EXISTS excalibase_claim.shown (one INT PRIMARY KEY, number BIGINT NOT NULL)`},
		holder: `SELECT COALESCE(IS_USED_LOCK('excalibase claim'), 0)`,
		take:   `SELECT COALESCE(GET_LOCK('excalibase claim', 0), 0)`,
		cut:    `KILL ?`,
		read:   `SELECT COALESCE(max(number), 0) FROM excalibase_claim.shown`,
		write:  `INSERT INTO excalibase_claim.shown VALUES (1, ?) ON DUPLICATE KEY UPDATE number = VALUES(number)`,
	}
)

// InSQL runs work on one session of the customer's database that shows number first. The session of an older claim is cut
// off and has ended before work begins; an older number is refused. work must use only the session it is given: a new one
// would not have shown its number. In Postgres it finds only pg_catalog there, so it names the schema of all else.
func InSQL(ctx context.Context, db *sql.DB, d sqlDialect, number int64, work func(conn *sql.Conn) error) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	// Ended, not given back to the pool: it holds the lock.
	defer func() { _ = conn.Raw(func(any) error { return errEnd }); _ = conn.Close() }()
	if d.pin != "" {
		if _, err := conn.ExecContext(ctx, d.pin); err != nil {
			return err
		}
	}
	shown := shownNumber{conn: conn, dialect: d, number: number}
	if err := shown.takeTurn(ctx); err != nil {
		return err
	}
	if err := shown.write(ctx); err != nil {
		return err
	}
	return work(conn)
}

// shownNumber is one session that is about to show number.
type shownNumber struct {
	conn    *sql.Conn
	dialect sqlDialect
	number  int64
}

func (s shownNumber) ask(ctx context.Context, q string) (n int64, err error) {
	err = s.conn.QueryRowContext(ctx, q).Scan(&n)
	return n, err
}

// notOld refuses when a higher number was shown here.
func (s shownNumber) notOld(ctx context.Context) error {
	there, err := s.ask(ctx, s.dialect.there)
	if err != nil || there == 0 {
		return err
	}
	highest, err := s.ask(ctx, s.dialect.read)
	if err == nil && highest > s.number {
		return storage.ErrOldNumber
	}
	return err
}

// takeTurn takes the lock, and cuts off the session that has it unless that one is newer.
func (s shownNumber) takeTurn(ctx context.Context) error {
	for {
		// The holder is read before the number: a newer claim that comes in between is seen by its number.
		holder, err := s.ask(ctx, s.dialect.holder)
		if err != nil {
			return err
		}
		if err := s.notOld(ctx); err != nil {
			return err
		}
		got, err := s.ask(ctx, s.dialect.take)
		if err != nil {
			return err
		}
		if got == 1 {
			break
		}
		if holder != 0 {
			// Gone already is as good.
			_, _ = s.conn.ExecContext(ctx, s.dialect.cut, holder)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	// Again under the lock: a newer claim may have come and gone.
	return s.notOld(ctx)
}

// write shows the number, in a table it makes when the database has none of ours.
func (s shownNumber) write(ctx context.Context) error {
	// Asked by the table and not by its number: a table that is there and empty is ours, from a try that ended there.
	there, err := s.ask(ctx, s.dialect.there)
	if err != nil {
		return err
	}
	if there == 0 {
		for _, q := range s.dialect.make {
			if _, err := s.conn.ExecContext(ctx, q); err != nil {
				return err
			}
		}
	}
	_, err = s.conn.ExecContext(ctx, s.dialect.write, s.number)
	return err
}
