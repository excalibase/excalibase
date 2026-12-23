package schema

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/pgreadonly"
	"github.com/lib/pq"
)

// The SQL runner answers Studio, not an export: past these the result is cut
// short and flagged, so one tenant's wide query cannot fill the control
// plane's memory.
const (
	MaxQueryRows  = 1000
	MaxQueryBytes = 5 << 20

	defaultStatementTimeout = 30 * time.Second
	// cancelGrace lets the server-side timeout answer first with its own
	// message; the client deadline is the backstop the tenant cannot lift.
	cancelGrace = 2 * time.Second
)

// Introspector provides PostgreSQL schema introspection.
type Introspector struct {
	// offersPlatformExtensions: see OfferPlatformExtensions.
	offersPlatformExtensions bool
	statementTimeout         time.Duration
	lockPolicy               LockPolicy
}

func NewIntrospector() *Introspector {
	return &Introspector{statementTimeout: defaultStatementTimeout, lockPolicy: DefaultLockPolicy()}
}

// WithLockPolicy sets how long SQL waits for a lock and how often it is retried.
func (i *Introspector) WithLockPolicy(policy LockPolicy) *Introspector {
	i.lockPolicy = policy
	return i
}

// WithStatementTimeout bounds every statement the SQL runner executes.
func (i *Introspector) WithStatementTimeout(d time.Duration) *Introspector {
	i.statementTimeout = d
	return i
}

// bounded gives a runner call its deadline. A statement past it is cancelled
// on the server even if the tenant's SQL turned statement_timeout off.
func (i *Introspector) bounded(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, i.statementTimeout+cancelGrace)
}

func (i *Introspector) GetTables(ctx context.Context, db *sql.DB, schemaName string) ([]TableInfo, error) {
	rows, err := db.QueryContext(ctx, tablesQuery, schemaName)
	if err != nil {
		return nil, fmt.Errorf("query tables: %w", err)
	}
	defer rows.Close()

	tables := make([]TableInfo, 0)
	for rows.Next() {
		var t TableInfo
		if err := rows.Scan(&t.Name, &t.Schema, &t.Type); err != nil {
			return nil, fmt.Errorf("scan table: %w", err)
		}
		tables = append(tables, t)
	}
	return tables, rows.Err()
}

func (i *Introspector) GetColumns(ctx context.Context, db *sql.DB, schemaName, tableName string) ([]ColumnInfo, error) {
	rows, err := db.QueryContext(ctx, columnsQuery, schemaName, tableName)
	if err != nil {
		return nil, fmt.Errorf("query columns: %w", err)
	}
	defer rows.Close()

	columns := make([]ColumnInfo, 0)
	for rows.Next() {
		var c ColumnInfo
		var isNullable string
		if err := rows.Scan(
			&c.Name, &c.DataType, &isNullable, &c.DefaultValue,
			&c.OrdinalPosition, &c.CharacterMaximumLength,
			&c.NumericPrecision, &c.NumericScale, &c.ElementType,
			&c.PrimaryKey, &c.Unique,
		); err != nil {
			return nil, fmt.Errorf("scan column: %w", err)
		}
		c.Nullable = isNullable == "YES"
		columns = append(columns, c)
	}
	return columns, rows.Err()
}

func (i *Introspector) GetRelationships(ctx context.Context, db *sql.DB, schemaName string) ([]RelationshipInfo, error) {
	rows, err := db.QueryContext(ctx, relationshipsQuery, schemaName)
	if err != nil {
		return nil, fmt.Errorf("query relationships: %w", err)
	}
	defer rows.Close()

	rels := make([]RelationshipInfo, 0)
	for rows.Next() {
		var r RelationshipInfo
		if err := rows.Scan(&r.ConstraintName, &r.SourceTable, &r.SourceColumn,
			&r.TargetTable, &r.TargetColumn, &r.OnDelete, &r.OnUpdate); err != nil {
			return nil, fmt.Errorf("scan relationship: %w", err)
		}
		rels = append(rels, r)
	}
	return rels, rows.Err()
}

func (i *Introspector) GetIndexes(ctx context.Context, db *sql.DB, schemaName, tableName string) ([]IndexInfo, error) {
	rows, err := db.QueryContext(ctx, indexesQuery, schemaName, tableName)
	if err != nil {
		return nil, fmt.Errorf("query indexes: %w", err)
	}
	defer rows.Close()

	indexes := make([]IndexInfo, 0)
	for rows.Next() {
		var idx IndexInfo
		var indexDef string
		if err := rows.Scan(&idx.Name, &idx.TableName, &indexDef); err != nil {
			return nil, fmt.Errorf("scan index: %w", err)
		}
		idx.Unique = strings.Contains(strings.ToUpper(indexDef), "UNIQUE")
		idx.Type = parseIndexType(indexDef)
		idx.Columns = parseIndexColumns(indexDef)
		indexes = append(indexes, idx)
	}
	return indexes, rows.Err()
}

// GetCheckConstraints lists the table's CHECK constraints with the columns each reads.
func (i *Introspector) GetCheckConstraints(ctx context.Context, db *sql.DB, schemaName, tableName string) ([]CheckConstraint, error) {
	rows, err := db.QueryContext(ctx, checkConstraintsQuery, schemaName, tableName)
	if err != nil {
		return nil, fmt.Errorf("query check constraints: %w", err)
	}
	defer rows.Close()
	checks := make([]CheckConstraint, 0)
	for rows.Next() {
		check := CheckConstraint{Columns: []string{}}
		if err := rows.Scan(&check.Name, &check.Definition, pq.Array(&check.Columns)); err != nil {
			return nil, fmt.Errorf("scan check constraint: %w", err)
		}
		checks = append(checks, check)
	}
	return checks, rows.Err()
}

const checkConstraintsQuery = `SELECT /* excalibase:platform */ con.conname, pg_get_constraintdef(con.oid),
       COALESCE(ARRAY(SELECT att.attname::text FROM unnest(con.conkey) AS key(num)
                      JOIN pg_attribute att ON att.attrelid = con.conrelid AND att.attnum = key.num
                      ORDER BY att.attnum), '{}')
FROM pg_constraint con
JOIN pg_class rel ON rel.oid = con.conrelid
JOIN pg_namespace nsp ON nsp.oid = rel.relnamespace
WHERE con.contype = 'c' AND nsp.nspname = $1 AND rel.relname = $2
ORDER BY con.conname`

// ExecuteDDL runs statements for their effect outside a transaction block, so
// CONCURRENTLY and VACUUM stay possible. The lock policy is set on the
// session, and taken off again before the connection returns to the pool.
func (i *Introspector) ExecuteDDL(ctx context.Context, db *sql.DB, ddl string) DDLResult {
	ctx, cancel := i.bounded(ctx)
	defer cancel()
	affected, err := i.lockPolicy.ExecPostgres(ctx, db, ddl)
	refused := ctx.Err() == nil && ServerReported(err)
	var busy *LockBusyError
	if errors.As(err, &busy) {
		return DDLResult{Error: busy.Message, Guide: busy.Guide, ServerRefused: refused}
	}
	if err != nil {
		return DDLResult{Error: userMessage(err), ServerRefused: refused}
	}
	return DDLResult{Success: true, UpdateCount: int(affected)}
}

// resetLockTimeout returns the session to the pool's own setting. A
// connection that cannot be reset is dropped rather than reused.
func resetLockTimeout(conn *sql.Conn) {
	if _, err := conn.ExecContext(context.Background(), "RESET lock_timeout"); err != nil {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
	}
}

// isReadQuery returns true if the query starts with a read-only SQL keyword.
func isReadQuery(query string) bool {
	trimmed := strings.TrimSpace(strings.ToUpper(query))
	return strings.HasPrefix(trimmed, "SELECT") ||
		strings.HasPrefix(trimmed, "EXPLAIN") ||
		strings.HasPrefix(trimmed, "WITH") ||
		strings.HasPrefix(trimmed, "SHOW") ||
		strings.HasPrefix(trimmed, "TABLE") ||
		strings.HasPrefix(trimmed, "VALUES")
}

func (i *Introspector) ExecuteQuery(ctx context.Context, db *sql.DB, query string) QueryResult {
	ctx, cancel := i.bounded(ctx)
	defer cancel()
	ownTimeout := setsOwnPostgresLockTimeout(query)
	return i.lockPolicy.run(ctx, !ownTimeout && safeToRunAgain(query), PostgresSchemaChangeGuide, func() QueryResult {
		return i.runInTransaction(ctx, db, query, !ownTimeout)
	})
}

// runInTransaction is one try of a query. A failure leaves nothing applied
// unless the script commits itself, which the lock policy checks before it runs it again.
func (i *Introspector) runInTransaction(ctx context.Context, db *sql.DB, query string, boundLock bool) QueryResult {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return QueryResult{Error: userMessage(fmt.Errorf(beginTxFormat, err))}
	}
	defer tx.Rollback()
	if err := pgreadonly.Follow(ctx, tx); err != nil {
		return QueryResult{Error: userMessage(err)}
	}

	timeout := fmt.Sprintf("SET LOCAL statement_timeout = %d", i.statementTimeout.Milliseconds())
	if _, err := tx.ExecContext(ctx, timeout); err != nil {
		return QueryResult{Error: userMessage(fmt.Errorf("set timeout: %w", err))}
	}
	if boundLock {
		lock := fmt.Sprintf("SET LOCAL lock_timeout = %d", i.lockPolicy.postgresLockMillis())
		if _, err := tx.ExecContext(ctx, lock); err != nil {
			return QueryResult{Error: userMessage(fmt.Errorf(setLockTimeoutFormat, err))}
		}
	}

	if isReadQuery(query) || returnsRows(query) {
		return i.executeReadQuery(ctx, tx, query)
	}
	return i.executeDMLQuery(ctx, tx, query)
}

// postgresFailure is a failed statement as the SQL editor shows it, marked
// when a lock timeout caused it.
func postgresFailure(ctx context.Context, err error) QueryResult {
	return QueryResult{Error: userMessage(err), lockTimedOut: isPostgresLockTimeout(err), ServerRefused: ctx.Err() == nil && ServerReported(err)}
}

// executeReadQuery runs a SELECT/EXPLAIN/WITH/SHOW query inside tx and returns the row set.
func (i *Introspector) executeReadQuery(ctx context.Context, tx interface {
	QueryContext(context.Context, string, ...interface{}) (*sql.Rows, error)
	Commit() error
}, query string) QueryResult {
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return postgresFailure(ctx, AsStatementTimeout(err, i.statementTimeout))
	}
	result := readResult(rows, i.statementTimeout)
	if result.Error != "" {
		return result
	}
	if err := tx.Commit(); err != nil {
		return QueryResult{Error: userMessage(fmt.Errorf("commit: %w", err))}
	}
	return result
}

// readResult reads a row set up to the runner's caps and closes it. limit is the
// statement timeout the query ran under (zero: none of ours), named when it stops the read.
func readResult(rows *sql.Rows, limit time.Duration) QueryResult {
	defer rows.Close()
	colTypes, err := rows.ColumnTypes()
	if err != nil {
		return QueryResult{Error: userMessage(fmt.Errorf("column types: %w", AsStatementTimeout(err, limit)))}
	}
	columns := make([]ColumnMeta, len(colTypes))
	for idx, ct := range colTypes {
		columns[idx] = ColumnMeta{Name: ct.Name(), DataType: ct.DatabaseTypeName()}
	}
	resultRows, truncated, err := collectRows(rows, len(colTypes))
	if err != nil {
		return QueryResult{Error: userMessage(AsStatementTimeout(err, limit))}
	}
	// Closing drains what was not kept, so a data-modifying WITH still commits.
	if err := rows.Close(); err != nil {
		return QueryResult{Error: userMessage(AsStatementTimeout(err, limit))}
	}
	return QueryResult{Columns: columns, Rows: resultRows, Truncated: truncated}
}

// collectRows keeps rows until MaxQueryRows or MaxQueryBytes would be passed.
func collectRows(rows *sql.Rows, width int) ([][]interface{}, bool, error) {
	var kept [][]interface{}
	held := 0
	for rows.Next() {
		if len(kept) == MaxQueryRows {
			return kept, true, nil
		}
		row, size, err := scanRow(rows, width)
		if err != nil {
			return nil, false, err
		}
		if held+size > MaxQueryBytes {
			return kept, true, nil
		}
		held += size
		kept = append(kept, row)
	}
	return kept, false, rows.Err()
}

func scanRow(rows *sql.Rows, width int) ([]interface{}, int, error) {
	vals := make([]interface{}, width)
	ptrs := make([]interface{}, width)
	for idx := range vals {
		ptrs[idx] = &vals[idx]
	}
	if err := rows.Scan(ptrs...); err != nil {
		return nil, 0, fmt.Errorf("scan row: %w", err)
	}
	size := 0
	for idx, v := range vals {
		if b, ok := v.([]byte); ok {
			vals[idx] = string(b)
			size += len(b)
		} else if str, ok := v.(string); ok {
			size += len(str)
		} else {
			size += 16
		}
	}
	return vals, size, nil
}

// executeDMLQuery runs a DML/DDL statement inside tx and returns the affected-row count.
func (i *Introspector) executeDMLQuery(ctx context.Context, tx interface {
	ExecContext(context.Context, string, ...interface{}) (sql.Result, error)
	Commit() error
}, query string) QueryResult {
	result, err := tx.ExecContext(ctx, query)
	if err != nil {
		return postgresFailure(ctx, AsStatementTimeout(err, i.statementTimeout))
	}
	affected, _ := result.RowsAffected()
	if err := tx.Commit(); err != nil {
		return QueryResult{Error: userMessage(fmt.Errorf("commit: %w", err)), ServerRefused: ctx.Err() == nil && ServerReported(err)}
	}
	return QueryResult{Command: "EXEC", AffectedRows: affected}
}

func (i *Introspector) TestConnection(ctx context.Context, db *sql.DB) bool {
	return db.PingContext(ctx) == nil
}

// --- SQL queries ---

// tablesQuery leaves out the views an extension owns (pg_stat_statements on
// every new database): nobody made them, and they read as the person's tables.
const tablesQuery = `SELECT /* excalibase:platform */ table_name, table_schema, table_type
FROM information_schema.tables
WHERE table_schema = $1
AND table_type IN ('BASE TABLE', 'VIEW')
AND NOT (table_type = 'VIEW' AND EXISTS (
    SELECT 1 FROM pg_depend d
    JOIN pg_class c ON c.oid = d.objid
    JOIN pg_namespace n ON n.oid = c.relnamespace
    WHERE d.classid = 'pg_class'::regclass AND d.deptype = 'e'
      AND n.nspname = table_schema AND c.relname = table_name
))
-- The platform's extension schema holds no table of the customer's.
AND NOT (table_schema = 'extensions' AND EXISTS (
    SELECT 1 FROM pg_namespace n JOIN pg_roles r ON r.oid = n.nspowner
    WHERE n.nspname = table_schema AND r.rolsuper
))
ORDER BY table_name`

// columnsQuery flags a column unique only when a UNIQUE constraint covers it
// alone: one that is unique only together with others is not, and a column in
// several constraints is still one row (EXC-598).
const columnsQuery = `SELECT /* excalibase:platform */ c.column_name, c.data_type, c.is_nullable, c.column_default,
       c.ordinal_position, c.character_maximum_length,
       c.numeric_precision, c.numeric_scale,
       COALESCE((SELECT format_type(t.typelem, NULL) FROM pg_type t
                 JOIN pg_namespace tn ON tn.oid = t.typnamespace
                 WHERE c.data_type = 'ARRAY' AND t.typname = c.udt_name AND tn.nspname = c.udt_schema), '') AS element_type,
       EXISTS (
           SELECT 1 FROM pg_constraint con
           JOIN pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = ANY(con.conkey)
           WHERE con.contype = 'p' AND con.conrelid = cls.oid AND a.attname = c.column_name
       ) AS is_primary_key,
       EXISTS (
           SELECT 1 FROM pg_constraint con
           JOIN pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = con.conkey[1]
           WHERE con.contype = 'u' AND cardinality(con.conkey) = 1
             AND con.conrelid = cls.oid AND a.attname = c.column_name
       ) AS is_unique
FROM information_schema.columns c
JOIN pg_namespace ns ON ns.nspname = c.table_schema
JOIN pg_class cls ON cls.relnamespace = ns.oid AND cls.relname = c.table_name
WHERE c.table_schema = $1 AND c.table_name = $2
ORDER BY c.ordinal_position`

// relationshipsQuery lists one row per column pair of each foreign key, the
// source and target columns paired by position, so a composite key is not a
// cross product (EXC-598).
const relationshipsQuery = `SELECT /* excalibase:platform */
    c.conname AS constraint_name,
    src.relname AS source_table,
    sa.attname AS source_column,
    tgt.relname AS target_table,
    ta.attname AS target_column,
    CASE c.confdeltype
        WHEN 'a' THEN 'NO ACTION' WHEN 'r' THEN 'RESTRICT'
        WHEN 'c' THEN 'CASCADE' WHEN 'n' THEN 'SET NULL'
        WHEN 'd' THEN 'SET DEFAULT' ELSE 'NO ACTION'
    END AS on_delete,
    CASE c.confupdtype
        WHEN 'a' THEN 'NO ACTION' WHEN 'r' THEN 'RESTRICT'
        WHEN 'c' THEN 'CASCADE' WHEN 'n' THEN 'SET NULL'
        WHEN 'd' THEN 'SET DEFAULT' ELSE 'NO ACTION'
    END AS on_update
FROM pg_constraint c
JOIN pg_class src ON src.oid = c.conrelid
JOIN pg_class tgt ON tgt.oid = c.confrelid
JOIN pg_namespace n ON n.oid = src.relnamespace
CROSS JOIN LATERAL unnest(c.conkey, c.confkey) WITH ORDINALITY AS k(source_attnum, target_attnum, position)
JOIN pg_attribute sa ON sa.attrelid = c.conrelid AND sa.attnum = k.source_attnum
JOIN pg_attribute ta ON ta.attrelid = c.confrelid AND ta.attnum = k.target_attnum
WHERE c.contype = 'f' AND n.nspname = $1
ORDER BY c.conname, k.position`

const indexesQuery = `SELECT /* excalibase:platform */ indexname, tablename, indexdef
FROM pg_indexes
WHERE schemaname = $1 AND tablename = $2
ORDER BY indexname`

// --- helpers ---

func parseIndexType(def string) string {
	upper := strings.ToUpper(def)
	switch {
	case strings.Contains(upper, "USING HASH"):
		return "hash"
	case strings.Contains(upper, "USING GIN"):
		return "gin"
	case strings.Contains(upper, "USING GIST"):
		return "gist"
	case strings.Contains(upper, "USING BRIN"):
		return "brin"
	default:
		return "btree"
	}
}

func parseIndexColumns(def string) []string {
	start := strings.LastIndex(def, "(")
	end := strings.LastIndex(def, ")")
	if start < 0 || end < 0 || end <= start {
		return []string{}
	}
	colsPart := def[start+1 : end]
	parts := strings.Split(colsPart, ",")
	cols := make([]string, 0, len(parts))
	for _, p := range parts {
		cols = append(cols, strings.TrimSpace(p))
	}
	return cols
}
