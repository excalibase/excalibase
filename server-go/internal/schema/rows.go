package schema

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

const sqlWhere = " WHERE "

// allowedOperators is the allowlist of valid filter operators.
var allowedOperators = map[string]string{
	"=":           "=",
	"!=":          "!=",
	">":           ">",
	"<":           "<",
	">=":          ">=",
	"<=":          "<=",
	"like":        "LIKE",
	"ilike":       "ILIKE",
	"is_null":     "IS NULL",
	"is_not_null": "IS NOT NULL",
}

// validateSortOrder validates that order is "asc" or "desc".
func validateSortOrder(order string) error {
	switch strings.ToLower(order) {
	case "asc", "desc":
		return nil
	default:
		return invalidInput("invalid sort order: %q (must be asc or desc)", order)
	}
}

// GetRows returns paginated rows from a table.
func (i *Introspector) GetRows(ctx context.Context, db *sql.DB, schema, table string, opts RowQueryOpts) (*RowsResult, error) {
	opts = applyRowDefaults(opts)

	dataSQL, countSQL, dataArgs, whereArgs, err := buildSelectQuery(schema, table, opts)
	if err != nil {
		return nil, err
	}

	var totalCount int64
	if err := db.QueryRowContext(ctx, countSQL, whereArgs...).Scan(&totalCount); err != nil {
		return nil, fmt.Errorf("count rows: %w", err)
	}

	rows, err := db.QueryContext(ctx, dataSQL, dataArgs...)
	if err != nil {
		return nil, fmt.Errorf("query rows: %w", err)
	}
	defer rows.Close()

	columns, resultRows, err := scanQueryRows(rows)
	if err != nil {
		return nil, err
	}

	result := &RowsResult{Columns: columns, Rows: resultRows, TotalCount: totalCount}
	if totalCount == 0 && len(opts.Filters) == 0 {
		if result.RowPolicy, err = hiddenRows(ctx, db, schema, table); err != nil {
			return nil, err
		}
	}
	return result, nil
}

// applyRowDefaults clamps limit and offset to safe ranges.
func applyRowDefaults(opts RowQueryOpts) RowQueryOpts {
	if opts.Limit <= 0 {
		opts.Limit = 50
	}
	if opts.Limit > 1000 {
		opts.Limit = 1000
	}
	if opts.Offset < 0 {
		opts.Offset = 0
	}
	return opts
}

// buildSelectQuery builds the data and count SQL statements from the query options.
func buildSelectQuery(schema, table string, opts RowQueryOpts) (dataSQL, countSQL string, dataArgs, whereArgs []interface{}, err error) {
	fqn := QuoteIdent(schema) + "." + QuoteIdent(table)

	whereClauses, whereArgs, err := buildWhereClause(opts.Filters)
	if err != nil {
		return "", "", nil, nil, fmt.Errorf("build where: %w", err)
	}

	whereSQL := ""
	if len(whereClauses) > 0 {
		whereSQL = sqlWhere + strings.Join(whereClauses, " AND ")
	}

	countSQL = "SELECT COUNT(*) FROM " + fqn + whereSQL
	dataSQL = "SELECT * FROM " + fqn + whereSQL

	if opts.Sort != "" {
		if err := ValidateColumnName(opts.Sort); err != nil {
			return "", "", nil, nil, fmt.Errorf("invalid sort column: %w", err)
		}
		order := "ASC"
		if opts.Order != "" {
			if err := validateSortOrder(opts.Order); err != nil {
				return "", "", nil, nil, err
			}
			order = strings.ToUpper(opts.Order)
		}
		dataSQL += " ORDER BY " + QuoteIdent(opts.Sort) + " " + order
	}

	nextParam := len(whereArgs) + 1
	dataSQL += fmt.Sprintf(" LIMIT $%d OFFSET $%d", nextParam, nextParam+1)
	dataArgs = append(whereArgs, opts.Limit, opts.Offset)

	return dataSQL, countSQL, dataArgs, whereArgs, nil
}

// scanQueryRows extracts column metadata and scans all rows from the result set.
func scanQueryRows(rows *sql.Rows) ([]ColumnMeta, [][]interface{}, error) {
	colTypes, err := rows.ColumnTypes()
	if err != nil {
		return nil, nil, fmt.Errorf("column types: %w", err)
	}

	columns := make([]ColumnMeta, len(colTypes))
	for idx, ct := range colTypes {
		columns[idx] = ColumnMeta{
			Name:     ct.Name(),
			DataType: ct.DatabaseTypeName(),
		}
	}

	resultRows := make([][]interface{}, 0)
	for rows.Next() {
		vals := make([]interface{}, len(colTypes))
		ptrs := make([]interface{}, len(colTypes))
		for idx := range vals {
			ptrs[idx] = &vals[idx]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, nil, fmt.Errorf("scan row: %w", err)
		}
		row := make([]interface{}, len(vals))
		for idx, v := range vals {
			row[idx] = cellValue(columns[idx].DataType, v)
		}
		resultRows = append(resultRows, row)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterate rows: %w", err)
	}

	return columns, resultRows, nil
}

// cellValue is a scanned value as the API writes it. A DATE is a day, so it
// keeps no time of day or zone; MySQL's driver already answers it as text.
func cellValue(dataType string, value interface{}) interface{} {
	switch v := value.(type) {
	case []byte:
		return string(v)
	case time.Time:
		if dataType == "DATE" {
			return v.Format(time.DateOnly)
		}
	}
	return value
}

// InsertRow inserts a new row into a table and returns the inserted row.
func (i *Introspector) InsertRow(ctx context.Context, db *sql.DB, schema, table string, data map[string]interface{}) (*QueryResult, error) {
	query, args, err := buildInsertQuery(schema, table, data)
	if err != nil {
		return nil, err
	}

	var inserted *QueryResult
	err = i.writeRow(ctx, db, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return fmt.Errorf("insert row: %w", err)
		}
		defer rows.Close()
		columns, resultRows, err := scanQueryRows(rows)
		if err != nil {
			return err
		}
		inserted = &QueryResult{Columns: columns, Rows: resultRows}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return inserted, nil
}

// buildInsertQuery constructs the INSERT ... RETURNING * SQL and its arguments
// from a data map; no values inserts a row of defaults. Keys are sorted for
// deterministic parameter ordering.
func buildInsertQuery(schema, table string, data map[string]interface{}) (string, []interface{}, error) {
	fqn := QuoteIdent(schema) + "." + QuoteIdent(table)
	if len(data) == 0 {
		return "INSERT INTO " + fqn + " DEFAULT VALUES RETURNING *", nil, nil
	}

	keys := sortedKeys(data)
	quotedCols := make([]string, 0, len(keys))
	placeholders := make([]string, 0, len(keys))
	args := make([]interface{}, 0, len(keys))

	for idx, k := range keys {
		value, err := rowArg(data[k])
		if err != nil {
			return "", nil, fmt.Errorf("column %q: %w", k, err)
		}
		quotedCols = append(quotedCols, QuoteIdent(k))
		placeholders = append(placeholders, fmt.Sprintf("$%d", idx+1))
		args = append(args, value)
	}

	query := "INSERT INTO " + fqn +
		" (" + strings.Join(quotedCols, ", ") + ")" +
		" VALUES (" + strings.Join(placeholders, ", ") + ")" +
		" RETURNING *"
	return query, args, nil
}

func sortedKeys(data map[string]interface{}) []string {
	keys := make([]string, 0, len(data))
	for k := range data {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// rowArg is a decoded JSON value as Postgres takes it: a number as written
// (no float64 rounding) and an object or array as JSON text for json/jsonb.
func rowArg(value interface{}) (interface{}, error) {
	switch v := value.(type) {
	case json.Number:
		return v.String(), nil
	case map[string]interface{}, []interface{}:
		text, err := json.Marshal(v)
		if err != nil {
			return nil, invalidInput("value is not valid JSON")
		}
		return string(text), nil
	}
	return value, nil
}

// UpdateRow updates a row by primary key.
func (i *Introspector) UpdateRow(ctx context.Context, db *sql.DB, schema, table, pkColumn, pkValue string, data map[string]interface{}) error {
	query, args, err := buildUpdateQuery(schema, table, pkColumn, pkValue, data)
	if err != nil {
		return err
	}
	return i.writeRow(ctx, db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return fmt.Errorf("update row: %w", err)
		}
		return nil
	})
}

// buildUpdateQuery constructs UPDATE ... SET with every value and the key bound.
func buildUpdateQuery(schema, table, pkColumn, pkValue string, data map[string]interface{}) (string, []interface{}, error) {
	if len(data) == 0 {
		return "", nil, invalidInput("data is required")
	}

	fqn := QuoteIdent(schema) + "." + QuoteIdent(table)

	keys := sortedKeys(data)
	setClauses := make([]string, 0, len(keys))
	args := make([]interface{}, 0, len(keys)+1)

	for idx, k := range keys {
		value, err := rowArg(data[k])
		if err != nil {
			return "", nil, fmt.Errorf("column %q: %w", k, err)
		}
		setClauses = append(setClauses, QuoteIdent(k)+" = "+fmt.Sprintf("$%d", idx+1))
		args = append(args, value)
	}

	// PK value is the last parameter
	pkParam := fmt.Sprintf("$%d", len(args)+1)
	args = append(args, pkValue)

	query := "UPDATE " + fqn +
		" SET " + strings.Join(setClauses, ", ") +
		sqlWhere + QuoteIdent(pkColumn) + " = " + pkParam
	return query, args, nil
}

// DeleteRow deletes a row by primary key.
func (i *Introspector) DeleteRow(ctx context.Context, db *sql.DB, schema, table, pkColumn, pkValue string) error {
	return i.writeRow(ctx, db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, buildDeleteQuery(schema, table, pkColumn), pkValue); err != nil { // NOSONAR: identifiers quoted by QuoteIdent, the key bound as $1
			return fmt.Errorf("delete row: %w", err)
		}
		return nil
	})
}

// buildDeleteQuery constructs DELETE ... WHERE with the key bound as $1.
func buildDeleteQuery(schema, table, pkColumn string) string {
	return "DELETE FROM " + QuoteIdent(schema) + "." + QuoteIdent(table) + sqlWhere + QuoteIdent(pkColumn) + " = $1"
}

// buildWhereClause builds WHERE clause fragments and corresponding args from filters.
func buildWhereClause(filters []RowFilter) ([]string, []interface{}, error) {
	if len(filters) == 0 {
		return nil, nil, nil
	}

	clauses := make([]string, 0, len(filters))
	args := make([]interface{}, 0, len(filters))
	paramIdx := 1

	for _, f := range filters {
		if err := ValidateColumnName(f.Column); err != nil {
			return nil, nil, fmt.Errorf("invalid filter column: %w", err)
		}
		sqlOp, ok := allowedOperators[strings.ToLower(f.Operator)]
		if !ok {
			return nil, nil, invalidInput("invalid operator: %q", f.Operator)
		}

		col := QuoteIdent(f.Column)

		switch strings.ToLower(f.Operator) {
		case "is_null":
			clauses = append(clauses, col+" IS NULL")
		case "is_not_null":
			clauses = append(clauses, col+" IS NOT NULL")
		default:
			clauses = append(clauses, col+" "+sqlOp+" "+fmt.Sprintf("$%d", paramIdx))
			args = append(args, f.Value)
			paramIdx++
		}
	}

	return clauses, args, nil
}
