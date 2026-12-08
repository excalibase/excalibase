package migrationcheck

import (
	"fmt"
	"regexp"
	"strings"
)

const (
	CodeUniqueBuildsIndex      = "unique_builds_index_under_lock"
	CodeDropIndexBlocks        = "drop_index_blocks"
	CodeRewriteMaintenance     = "rewrite_maintenance"
	CodeTruncateOrLock         = "truncate_or_lock_table"
	CodeEnumValueInTransaction = "enum_value_in_transaction"
)

// ident is a plain unquoted identifier: the only kind a generated name is built from.
const ident = `[a-z_][a-z0-9_]*`

var (
	addKey = regexp.MustCompile(`(?is)\badd\s+(?:constraint\s+(` + ident + `)\s+)?(unique|primary\s+key)\s*\(([^()]*)\)\s*$`)
	// usingIndex is the safe form; hasKeyOption is any option the rewrite would drop.
	usingIndex   = regexp.MustCompile(`(?is)\busing\s+index\b`)
	plainTable   = regexp.MustCompile(`(?is)^\s*alter\s+table\s+(?:if\s+exists\s+)?(?:only\s+)?(` + ident + `)\s+add\b`)
	dropIndex    = regexp.MustCompile(`(?is)^\s*drop\s+index\s+(concurrently\s+)?`)
	dropIfExists = regexp.MustCompile(`(?is)\bif\s+exists\b`)
	dropCascade  = regexp.MustCompile(`(?is)\bcascade\b`)
	reindex      = regexp.MustCompile(`(?is)^\s*reindex\s*(?:\([^()]*\))?\s*(index|table|schema|database|system)\b`)
	vacuumFull   = regexp.MustCompile(`(?is)^\s*vacuum\s+(?:full\b|\((?:[^()]*[,\s(])?full\s*(?:,|\)|\s+(?:true|on|1)\b))`)
	clusterStmt  = regexp.MustCompile(`(?is)^\s*cluster\b`)
	truncateStmt = regexp.MustCompile(`(?is)^\s*truncate\b`)
	lockStmt     = regexp.MustCompile(`(?is)^\s*lock\b`)
	lockMode     = regexp.MustCompile(`(?is)\bin\s+(access\s+share|row\s+share|row\s+exclusive|share\s+update\s+exclusive)\s+mode\b`)
	enumAdd      = regexp.MustCompile(`(?is)^\s*alter\s+type\s+.+?\badd\s+value\b`)
	identList    = regexp.MustCompile(`(?is)^\s*` + ident + `(?:\s*,\s*` + ident + `)*\s*$`)
)

func uniqueRule(s statement) *Finding {
	table := plainTable.FindStringSubmatch(s.masked)
	if alterTable.FindString(s.masked) == "" || usingIndex.MatchString(s.masked) {
		return nil
	}
	key := addKey.FindStringSubmatch(s.masked)
	if key == nil && !addUniqueLoose.MatchString(s.masked) {
		return nil
	}
	finding := &Finding{
		Code: CodeUniqueBuildsIndex, Severity: SeverityLock,
		Message: "ADD UNIQUE or ADD PRIMARY KEY builds its index while holding a lock that blocks writes. " +
			"Build the unique index CONCURRENTLY first, then attach it with ADD CONSTRAINT ... USING INDEX; " +
			"a primary key also needs its columns to be NOT NULL already, or Postgres scans the table to set it.",
	}
	if key == nil || table == nil || hasTopLevelComma(s.masked) {
		return finding
	}
	kind := strings.ToUpper(strings.Join(strings.Fields(key[2]), " "))
	columns := strings.TrimSpace(key[3])
	if !identList.MatchString(columns) {
		return finding
	}
	name := key[1]
	if name == "" {
		name = generatedKeyName(table[1], kind, columns)
	}
	finding.SafeSQL = fmt.Sprintf("CREATE UNIQUE INDEX CONCURRENTLY %s ON %s (%s)", name, table[1], columns)
	finding.FollowUp = fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s %s USING INDEX %s", table[1], name, kind, name)
	finding.RunOutsideTransaction = true
	return finding
}

var addUniqueLoose = regexp.MustCompile(`(?is)\badd\s+(?:constraint\s+(?:"[^"]+"|` + ident + `)\s+)?(?:unique|primary\s+key)\b`)

// generatedKeyName is the name Postgres itself gives an unnamed key.
func generatedKeyName(table, kind, columns string) string {
	if kind == "PRIMARY KEY" {
		return table + "_pkey"
	}
	parts := strings.Split(columns, ",")
	for index := range parts {
		parts[index] = strings.TrimSpace(parts[index])
	}
	return table + "_" + strings.Join(parts, "_") + "_key"
}

func dropIndexRule(s statement) *Finding {
	match := dropIndex.FindStringSubmatchIndex(s.masked)
	if match == nil || match[2] >= 0 {
		return nil
	}
	finding := &Finding{
		Code: CodeDropIndexBlocks, Severity: SeverityLock,
		Message: "DROP INDEX takes a lock that queues behind every running query on the table, and every new query then waits behind it. " +
			"DROP INDEX CONCURRENTLY waits without blocking them, but cannot run inside a transaction.",
	}
	if hasTopLevelComma(s.masked) || dropCascade.MatchString(s.masked) {
		return finding
	}
	finding.SafeSQL = s.with(match[1], "CONCURRENTLY ")
	finding.RunOutsideTransaction = true
	return finding
}

func maintenanceRule(s statement) *Finding {
	if match := reindex.FindStringSubmatchIndex(s.masked); match != nil {
		if concurrent.MatchString(s.masked) {
			return nil
		}
		finding := &Finding{
			Code: CodeRewriteMaintenance, Severity: SeverityLock,
			Message: "REINDEX blocks writes to the table while it rebuilds the index. REINDEX ... CONCURRENTLY rebuilds without blocking them " +
				"(Postgres 12 and later), but cannot run inside a transaction.",
		}
		if strings.EqualFold(s.masked[match[2]:match[3]], "system") {
			return finding
		}
		finding.SafeSQL = s.with(match[3], " CONCURRENTLY")
		finding.RunOutsideTransaction = true
		return finding
	}
	if vacuumFull.MatchString(s.masked) || clusterStmt.MatchString(s.masked) {
		return &Finding{
			Code: CodeRewriteMaintenance, Severity: SeverityLock,
			Message: "VACUUM FULL and CLUSTER rewrite the whole table while holding a lock that blocks reads and writes, and no online form exists in Postgres. " +
				"Plain VACUUM reclaims space for reuse without the lock; to shrink a table, run this when the table is quiet.",
		}
	}
	return nil
}

func truncateOrLockRule(s statement) *Finding {
	switch {
	case truncateStmt.MatchString(s.masked):
		return &Finding{
			Code: CodeTruncateOrLock, Severity: SeverityLock,
			Message: "TRUNCATE takes an ACCESS EXCLUSIVE lock, which blocks every read and write until it finishes. " +
				"To empty a big table without that lock, delete in batches with a backfill.",
		}
	case lockStmt.MatchString(s.masked) && !lockMode.MatchString(s.masked):
		return &Finding{
			Code: CodeTruncateOrLock, Severity: SeverityLock,
			Message: "LOCK TABLE without a light mode takes ACCESS EXCLUSIVE, which blocks every read and write until the transaction ends. " +
				"Name the lightest mode the statement needs, such as IN ACCESS SHARE MODE.",
		}
	}
	return nil
}

// enumRule flags ADD VALUE when statements follow it in the same script: they
// run in one transaction, and the new value cannot be used until it commits.
func enumRule(s statement) *Finding {
	if !enumAdd.MatchString(s.masked) || s.index >= s.count-1 {
		return nil
	}
	return &Finding{
		Code: CodeEnumValueInTransaction, Severity: SeverityLock,
		Message: "A new enum value cannot be used until the transaction that adds it commits, and this script runs its statements in one. " +
			"Run ALTER TYPE ... ADD VALUE on its own first, then the statements that use the value.",
		SafeSQL:               strings.TrimSpace(s.original),
		RunOutsideTransaction: true,
	}
}
