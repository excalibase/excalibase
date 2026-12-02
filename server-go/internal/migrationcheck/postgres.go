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
)

func checkPostgres(s statement) []Finding {
	var findings []Finding
	for _, rule := range []func(statement) *Finding{
		indexRule, constraintRule, columnRule, typeRule, breakingRule,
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
	finding.SafeSQL = s.with(len(strings.TrimRight(s.original, " \t\r\n")), " NOT VALID")
	if add[1] != "" {
		finding.FollowUp = fmt.Sprintf("ALTER TABLE %s VALIDATE CONSTRAINT %s", table[1], add[1])
	}
	return finding
}

func columnRule(s statement) *Finding {
	if !volatile.MatchString(s.masked) && !identity.MatchString(s.masked) {
		return nil
	}
	table := addColumn.FindStringSubmatchIndex(s.masked)
	if table == nil {
		return nil
	}
	finding := &Finding{
		Code: CodeColumnRewritesTable, Severity: SeverityLock,
		Message: "A volatile default, an identity or serial column, or a stored generated column makes Postgres rewrite " +
			"the whole table and its indexes while holding a strong lock. Add the column without it, fill the values in " +
			"batches, then add the constraint.",
	}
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

func breakingRule(s statement) *Finding {
	if alterTable.FindString(s.masked) == "" {
		return nil
	}
	if !dropCol.MatchString(s.masked) && !renameCol.MatchString(s.masked) && !renameTbl.MatchString(s.masked) {
		return nil
	}
	if renameCon.MatchString(s.masked) && !dropCol.MatchString(s.masked) {
		return nil
	}
	return &Finding{
		Code: CodeBreaking, Severity: SeverityBreaking,
		Message: "Dropping or renaming a column or table breaks every query and deployed version that still uses the old name. " +
			"Add the new name, move the application over, and drop the old one only once nothing reads it.",
	}
}
