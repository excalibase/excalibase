package migrationcheck

import (
	"fmt"
	"regexp"
	"strings"
)

const CodeAddNotNullNoDefault = "add_not_null_column_no_default"

var (
	notNullWord   = regexp.MustCompile(`(?is)\bnot\s+null\b`)
	defaultWord   = regexp.MustCompile(`(?is)\bdefault\b`)
	endsNotNull   = regexp.MustCompile(`(?is)^(.+?)\s+not\s+null\s*$`)
	plainIdentity = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// addNotNullColumnRule flags an added column that is NOT NULL and has no default: Postgres refuses it when the
// table already has rows. (MySQL fills the rows with the type's implicit default instead, so it never fails there.)
func addNotNullColumnRule(s statement) *Finding {
	column := ""
	for _, action := range addedColumns(s.masked) {
		if notNullWord.MatchString(action) && !defaultWord.MatchString(action) && !identity.MatchString(action) {
			column = action
			break
		}
	}
	if column == "" {
		return nil
	}
	finding := &Finding{
		Code: CodeAddNotNullNoDefault, Severity: SeverityLock,
		Message: "ADD COLUMN ... NOT NULL with no default fails when the table has any rows. Add the column as nullable, fill it in batches, " +
			"then add CHECK (column IS NOT NULL) NOT VALID, validate it without blocking writes, SET NOT NULL, and drop the check.",
	}
	if hasTopLevelComma(s.masked) {
		return finding
	}
	table := addColumn.FindStringSubmatchIndex(s.masked)
	if table == nil || strings.ContainsAny(s.masked[table[2]:table[3]], `".`) {
		return finding
	}
	name := pgAddColumnAction.FindStringSubmatch(column)
	tail := endsNotNull.FindStringSubmatch(column)
	if name == nil || tail == nil || !plainIdentity.MatchString(name[2]) {
		return finding
	}
	tableName, columnName := s.masked[table[2]:table[3]], name[2]
	loc := notNullWord.FindAllStringIndex(s.masked, -1)
	last := loc[len(loc)-1]
	finding.SafeSQL = strings.TrimSpace(s.original[:last[0]] + s.original[last[1]:])
	check := columnName + "_not_null"
	finding.FollowUp = fmt.Sprintf("ALTER TABLE %[1]s ADD CONSTRAINT %[2]s CHECK (%[3]s IS NOT NULL) NOT VALID; "+
		"ALTER TABLE %[1]s VALIDATE CONSTRAINT %[2]s; ALTER TABLE %[1]s ALTER COLUMN %[3]s SET NOT NULL; "+
		"ALTER TABLE %[1]s DROP CONSTRAINT %[2]s", tableName, check, columnName)
	return finding
}
