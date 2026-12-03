package backfill

import (
	"errors"
	"fmt"
	"strings"
)

// Plan is how one backfill is cut into batches: the key column it walks and
// how many keys each batch covers.
type Plan struct {
	Dialect   Dialect
	Statement Statement
	Key       string
	BatchSize int
}

// Validate refuses a plan that cannot be run in bounded batches.
func (p Plan) Validate() error {
	if p.Key == "" {
		return errors.New("the table needs a single-column primary key to be backfilled in batches")
	}
	if p.BatchSize < 1 {
		return errors.New("batch size must be at least 1")
	}
	for _, target := range p.Statement.Targets {
		if strings.EqualFold(target, p.Key) {
			return fmt.Errorf("SET changes the key column %s, which the batches are cut by", p.Key)
		}
	}
	return nil
}

// BoundSQL finds the last key of the next batch: the BatchSize-th key after
// the previous batch, bounded by the end key captured at the start. It
// returns no row when fewer remain. Parameters are [last,] end.
func (p Plan) BoundSQL(hasLast bool) string {
	key := p.quote(p.Key)
	return fmt.Sprintf("SELECT %s FROM %s WHERE %s ORDER BY %s LIMIT 1 OFFSET %d",
		key, p.table(), p.keyRange(hasLast), key, p.BatchSize-1)
}

// UpdateSQL runs the user's statement over one key range. The range comes
// first and the user's condition sits in brackets after it, so nothing in it
// can widen the batch. Parameters are [last,] hi.
func (p Plan) UpdateSQL(hasLast bool) string {
	condition := p.keyRange(hasLast)
	if p.Statement.Where != "" {
		condition += " AND (" + p.Statement.Where + ")"
	}
	return fmt.Sprintf("UPDATE %s SET %s WHERE %s", p.table(), p.Statement.Set, condition)
}

// MaxKeySQL reads the last key when the backfill starts: rows inserted after
// it are not chased.
func (p Plan) MaxKeySQL() string {
	return fmt.Sprintf("SELECT max(%s) FROM %s", p.quote(p.Key), p.table())
}

// MinKeySQL reads the first key, for progress.
func (p Plan) MinKeySQL() string {
	return fmt.Sprintf("SELECT min(%s) FROM %s", p.quote(p.Key), p.table())
}

func (p Plan) keyRange(hasLast bool) string {
	key := p.quote(p.Key)
	if !hasLast {
		return key + " <= " + p.placeholder(1)
	}
	return fmt.Sprintf("%s > %s AND %s <= %s", key, p.placeholder(1), key, p.placeholder(2))
}

func (p Plan) placeholder(n int) string {
	if p.Dialect == MySQL {
		return "?"
	}
	return fmt.Sprintf("$%d", n)
}

func (p Plan) table() string {
	if p.Statement.Schema == "" {
		return p.quote(p.Statement.Table)
	}
	return p.quote(p.Statement.Schema) + "." + p.quote(p.Statement.Table)
}

func (p Plan) quote(name string) string {
	if p.Dialect == MySQL {
		return "`" + strings.ReplaceAll(name, "`", "``") + "`"
	}
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// KeyTypeOK says whether a primary key of dataType can be walked in ranges:
// an integer or uuid, whose order is the database's own and exact. Text keys
// depend on collation and are refused.
func KeyTypeOK(d Dialect, dataType string) bool {
	kind := strings.ToLower(strings.TrimSpace(dataType))
	if open := strings.Index(kind, "("); open >= 0 {
		kind = kind[:open] + kind[strings.Index(kind, ")")+1:]
	}
	kind = strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(kind, " unsigned"), " zerofill"))
	if d == MySQL {
		switch kind {
		case "tinyint", "smallint", "mediumint", "int", "integer", "bigint":
			return true
		}
		return false
	}
	switch kind {
	case "smallint", "integer", "bigint", "int2", "int4", "int8", "uuid", "smallserial", "serial", "bigserial":
		return true
	}
	return false
}
