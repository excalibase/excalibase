package migrationcheck

import (
	"fmt"
	"regexp"
	"strings"
)

const name = `((?:"[^"]+"|[A-Za-z_][\w$]*)(?:\.(?:"[^"]+"|[A-Za-z_][\w$]*))?)`

var (
	createIndex = regexp.MustCompile(`(?is)^\s*create\s+(?:unique\s+)?index\s+`)
	concurrent  = regexp.MustCompile(`(?is)\bconcurrently\b`)
	alterTable  = regexp.MustCompile(`(?is)^\s*alter\s+table\s+(?:if\s+exists\s+)?(?:only\s+)?` + name)
	addConstr   = regexp.MustCompile(`(?is)\badd\s+(?:constraint\s+` + name + `\s+)?(?:check|foreign\s+key)\b`)
	notValid    = regexp.MustCompile(`(?is)\bnot\s+valid\b`)
	addColumn   = regexp.MustCompile(`(?is)^\s*alter\s+table\s+(?:if\s+exists\s+)?(?:only\s+)?` + name +
		`\s+add\s+(?:column\s+)?(?:if\s+not\s+exists\s+)?`)
	columnDef  = regexp.MustCompile(`(?is)^` + name + `\s+(.+?)(?:\s+(?:default|not\s+null|null|generated|constraint|references|check|unique|primary)\b|\s*$)`)
	volatile   = regexp.MustCompile(`(?is)\bdefault\s+\(*\s*(?:random|gen_random_uuid|uuid_generate_v[0-9a-z]*|clock_timestamp|timeofday|nextval|setseed|gen_random_bytes|txid_current)\s*\(`)
	identity   = regexp.MustCompile(`(?is)\bgenerated\s+(?:always|by\s+default)\s+as\s+identity\b|\bgenerated\s+always\s+as\s*\(.*\)\s*stored\b|\b(?:small|big)?serial\b`)
	typeChg    = regexp.MustCompile(`(?is)\balter\s+(?:column\s+)?` + name + `\s+(?:set\s+data\s+)?type\b`)
	dropCol    = regexp.MustCompile(`(?is)\bdrop\s+column\b`)
	renameCol  = regexp.MustCompile(`(?is)\brename\s+(?:column\s+)?` + name + `\s+to\b`)
	renameTbl  = regexp.MustCompile(`(?is)\brename\s+to\b`)
	serialOnly = regexp.MustCompile(`(?i)^(?:small|big)?serial$`)
	renameCon  = regexp.MustCompile(`(?is)\brename\s+constraint\b`)
	dropTable  = regexp.MustCompile(`(?is)^\s*drop\s+table\b`)
	setNotNull = regexp.MustCompile(`(?is)\balter\s+(?:column\s+)?` + name + `\s+set\s+not\s+null\b`)
)

func checkPostgres(s statement) []Finding {
	var findings []Finding
	for _, rule := range []func(statement) *Finding{
		indexRule, constraintRule, columnRule, typeRule, notNullRule, breakingRule, addNotNullColumnRule,
		uniqueRule, dropIndexRule, maintenanceRule, truncateOrLockRule, enumRule,
	} {
		if finding := rule(s); finding != nil {
			findings = append(findings, *finding)
		}
	}
	return findings
}

func indexRule(s statement) *Finding {
	match := createIndex.FindStringIndex(s.masked)
	if match == nil || concurrent.MatchString(s.masked) {
		return nil
	}
	return &Finding{
		Code: CodeIndexLocksWrites, Severity: SeverityLock,
		Message: "CREATE INDEX blocks inserts, updates and deletes on the table until it finishes. " +
			"CREATE INDEX CONCURRENTLY builds it without blocking writes, but cannot run inside a transaction.",
		SafeSQL:               s.with(match[1], "CONCURRENTLY "),
		RunOutsideTransaction: true,
	}
}

func constraintRule(s statement) *Finding {
	table := alterTable.FindStringSubmatch(s.masked)
	add := addConstr.FindStringSubmatch(s.masked)
	if table == nil || add == nil || notValid.MatchString(s.masked) {
		return nil
	}
	finding := &Finding{
		Code: CodeConstraintScansTable, Severity: SeverityLock,
		Message: "Adding this constraint scans the whole table while holding a strong lock. " +
			"NOT VALID skips the scan; VALIDATE CONSTRAINT then checks the old rows without blocking writes.",
	}
	if hasTopLevelComma(s.masked) {
		return finding
	}
	finding.SafeSQL = s.withSuffix(" NOT VALID")
	if add[1] != "" {
		finding.FollowUp = fmt.Sprintf("ALTER TABLE %s VALIDATE CONSTRAINT %s", table[1], add[1])
	}
	return finding
}

const columnRewriteMessage = "A volatile default, an identity or serial column, or a stored generated column makes Postgres rewrite " +
	"the whole table and its indexes while holding a strong lock. Add the column without it, fill the values in " +
	"batches, then add the constraint."

// columnRule flags an added column that rewrites the table. In an ALTER with several actions each added column is
// read on its own, so an identity added to an existing column by another action is not taken for one.
func columnRule(s statement) *Finding {
	if hasTopLevelComma(s.masked) {
		for _, column := range addedColumns(s.masked) {
			if volatile.MatchString(column) || identity.MatchString(column) {
				return &Finding{Code: CodeColumnRewritesTable, Severity: SeverityLock, Message: columnRewriteMessage}
			}
		}
		return nil
	}
	if !volatile.MatchString(s.masked) && !identity.MatchString(s.masked) {
		return nil
	}
	table := addColumn.FindStringSubmatchIndex(s.masked)
	if table == nil {
		return nil
	}
	finding := &Finding{Code: CodeColumnRewritesTable, Severity: SeverityLock, Message: columnRewriteMessage}
	rest := s.masked[table[1]:]
	column := columnDef.FindStringSubmatchIndex(rest)
	if column == nil || hasTopLevelComma(s.masked) || serialType(rest[column[4]:column[5]]) {
		return finding
	}
	end := table[1] + column[5]
	finding.SafeSQL = strings.TrimSpace(s.original[:end])
	return finding
}

func serialType(columnType string) bool {
	return serialOnly.MatchString(strings.TrimSpace(columnType))
}

func typeRule(s statement) *Finding {
	if alterTable.FindString(s.masked) == "" || !typeChg.MatchString(s.masked) {
		return nil
	}
	return &Finding{
		Code: CodeTypeChangeRewrites, Severity: SeverityLock,
		Message: "Changing a column's type can rewrite the whole table while holding a strong lock. " +
			"Add a new column of the new type, copy the values in batches, move the application over, then drop the old one.",
	}
}

// notNullRule offers the Postgres 12+ path: a CHECK that SET NOT NULL can
// trust, validated without blocking writes.
func notNullRule(s statement) *Finding {
	table := alterTable.FindStringSubmatch(s.masked)
	column := setNotNull.FindStringSubmatch(s.masked)
	if table == nil || column == nil {
		return nil
	}
	finding := &Finding{
		Code: CodeNotNullScansTable, Severity: SeverityLock,
		Message: "SET NOT NULL scans the whole table while holding an ACCESS EXCLUSIVE lock, which blocks reads and writes. " +
			"On Postgres 12 and later, add CHECK (column IS NOT NULL) NOT VALID, validate it without blocking writes, " +
			"then SET NOT NULL uses the check instead of scanning; drop the check afterwards.",
	}
	if hasTopLevelComma(s.masked) || strings.ContainsAny(column[1], `".`) {
		return finding
	}
	check := column[1] + "_not_null"
	finding.SafeSQL = fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s CHECK (%s IS NOT NULL) NOT VALID", table[1], check, column[1])
	finding.FollowUp = fmt.Sprintf("ALTER TABLE %[1]s VALIDATE CONSTRAINT %[2]s; ALTER TABLE %[1]s ALTER COLUMN %[3]s SET NOT NULL; "+
		"ALTER TABLE %[1]s DROP CONSTRAINT %[2]s", table[1], check, column[1])
	return finding
}

func breakingRule(s statement) *Finding {
	if !dropTable.MatchString(s.masked) && !breakingAlter(s.masked) {
		return nil
	}
	return &Finding{
		Code: CodeBreaking, Severity: SeverityBreaking,
		Message: "Dropping or renaming a column or table breaks every query and deployed version that still uses the old name. " +
			"Add the new name, move the application over, and drop the old one only once nothing reads it.",
	}
}

func breakingAlter(masked string) bool {
	if alterTable.FindString(masked) == "" {
		return false
	}
	if dropCol.MatchString(masked) || dropsColumn(masked, pgActionAfterPrefix, pgNotAColumn) {
		return true
	}
	return !renameCon.MatchString(masked) && (renameCol.MatchString(masked) || renameTbl.MatchString(masked))
}
