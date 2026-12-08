package migrationcheck

import (
	"regexp"
	"strings"
)

const (
	CodeMySQLTypeChangeCopies  = "mysql_type_change_copies"
	CodeMySQLPrimaryKeyRebuild = "mysql_primary_key_rebuild"
	CodeMySQLCharsetConvert    = "mysql_charset_convert"
	CodeMySQLRebuildsTable     = "mysql_rebuilds_table"
	CodeMySQLForeignKeyCopies  = "mysql_foreign_key_copies"
)

const mysqlOnlineOptions = ", ALGORITHM=INPLACE, LOCK=NONE"

// mysqlName is one column name, as written bare or in backticks.
const mysqlName = "(`[^`]+`|[\\w$]+)"

var (
	// onlineNamed is an ALTER that asks for an in-place or instant algorithm: MySQL then refuses a copy instead of making one.
	onlineNamed = regexp.MustCompile(`(?is)\balgorithm\s*=\s*(?:inplace|instant)\b`)
	lockNone    = regexp.MustCompile(`(?is)\block\s*=\s*none\b`)
	modifyCol   = regexp.MustCompile(`(?is)\bmodify\s+(?:column\s+)?` + mysqlName)
	changeCol   = regexp.MustCompile(`(?is)\bchange\s+(?:column\s+)?` + mysqlName + `\s+` + mysqlName)
	dropPK      = regexp.MustCompile(`(?is)\bdrop\s+primary\s+key\b`)
	addPK       = regexp.MustCompile(`(?is)\badd\s+(?:constraint\s+(?:` + mysqlName + `\s+)?)?primary\s+key\b`)
	convertCS   = regexp.MustCompile(`(?is)\bconvert\s+to\s+(?:character\s+set|charset)\b`)
	optimize    = regexp.MustCompile(`(?is)^\s*optimize\s+(?:(?:no_write_to_binlog|local)\s+)?table\b`)
	addFK       = regexp.MustCompile(`(?is)\badd\s+(?:constraint\s+(?:` + mysqlName + `\s+)?)?foreign\s+key\b`)
	setFKChecks = regexp.MustCompile(`(?is)^\s*set\s+(?:(?:session|local)\s+|@@(?:session\.)?)?foreign_key_checks\s*=\s*(\w+)`)
)

// changesInPlace is a CHANGE that keeps the column's name: a type or definition change, not a rename.
func changesInPlace(masked string) bool {
	for _, match := range changeCol.FindAllStringSubmatch(masked, -1) {
		if match[1] != match[2] {
			return false
		}
	}
	return changeCol.MatchString(masked)
}

// mysqlRenamesColumn is a CHANGE that gives the column a new name.
func mysqlRenamesColumn(masked string) bool {
	for _, match := range changeCol.FindAllStringSubmatch(masked, -1) {
		if match[1] != match[2] {
			return true
		}
	}
	return false
}

// checksTurnedOff reads a SET of foreign_key_checks: off, on, or not a SET of it.
func checksTurnedOff(masked string) (off, isSet bool) {
	match := setFKChecks.FindStringSubmatch(masked)
	if match == nil {
		return false, false
	}
	switch strings.ToLower(match[1]) {
	case "0", "off", "false":
		return true, true
	}
	return false, true
}

// mysqlOnlineRules are the changes whose online form is narrow or absent. It returns nil for any other statement.
func mysqlOnlineRules(s statement) []Finding {
	switch {
	case convertCS.MatchString(s.masked):
		if lockNone.MatchString(s.masked) {
			return []Finding{}
		}
		return []Finding{mysqlCharsetFinding()}
	case addFK.MatchString(s.masked) && !s.fkChecksOff:
		if onlineNamed.MatchString(s.masked) {
			return []Finding{}
		}
		return []Finding{mysqlForeignKeyFinding()}
	case dropPK.MatchString(s.masked) || addPK.MatchString(s.masked):
		return mysqlPrimaryKey(s)
	case modifyCol.MatchString(s.masked) || changesInPlace(s.masked):
		return mysqlTypeChange(s)
	}
	return nil
}

func mysqlPrimaryKey(s statement) []Finding {
	if onlineNamed.MatchString(s.masked) {
		return []Finding{}
	}
	finding := Finding{
		Code: CodeMySQLPrimaryKeyRebuild, Severity: SeverityLock,
		Message: "Changing the primary key rebuilds the whole table, because the data is stored in primary key order. " +
			"Adding one is done in place and lets writes continue, but it is a heavy rebuild. Dropping one on its own is a copy that blocks writes: " +
			"in one ALTER, DROP PRIMARY KEY, ADD PRIMARY KEY (...) is done in place. Define the key when the table is created where you can.",
	}
	if addPK.MatchString(s.masked) && !algorithmNamed(s.masked) {
		finding.SafeSQL = s.withSuffix(mysqlOnlineOptions)
	}
	return []Finding{finding}
}

func mysqlTypeChange(s statement) []Finding {
	if onlineNamed.MatchString(s.masked) {
		return []Finding{}
	}
	finding := Finding{
		Code: CodeMySQLTypeChangeCopies, Severity: SeverityLock,
		Message: "Changing a column's data type is only supported with ALGORITHM=COPY, which copies the table and blocks writes while it runs. " +
			"Only making a VARCHAR longer inside the same length-byte class (up to 255 bytes, or from 256 up) is done in place. " +
			"Naming ALGORITHM=INPLACE, LOCK=NONE makes MySQL refuse the change instead of copying; to change a type online, " +
			"add a new column of the new type, copy the values in batches, move the application over, then drop the old one.",
	}
	if !algorithmNamed(s.masked) {
		finding.SafeSQL = s.withSuffix(mysqlOnlineOptions)
	}
	return []Finding{finding}
}

func algorithmNamed(masked string) bool { return algorithm.MatchString(masked) }

func mysqlCharsetFinding() Finding {
	return Finding{
		Code: CodeMySQLCharsetConvert, Severity: SeverityLock,
		Message: "CONVERT TO CHARACTER SET rebuilds the table when the encoding differs, and MySQL does not let writes continue while it runs " +
			"(LOCK=NONE is refused). No online form exists: run it when the table is quiet, or add a column in the new character set, " +
			"copy the values in batches, then switch.",
	}
}

func mysqlForeignKeyFinding() Finding {
	return Finding{
		Code: CodeMySQLForeignKeyCopies, Severity: SeverityLock,
		Message: "With foreign_key_checks on, which is the default, adding a foreign key copies the whole table, and MySQL only does it in place " +
			"with foreign_key_checks off. Turning it off skips checking the existing rows, so find orphaned rows first " +
			"(a LEFT JOIN on the key), then SET foreign_key_checks=0 around the ALTER with ALGORITHM=INPLACE, LOCK=NONE, and turn it back on.",
	}
}

func mysqlOptimizeFinding() Finding {
	return Finding{
		Code: CodeMySQLRebuildsTable, Severity: SeverityLock,
		Message: "OPTIMIZE TABLE rebuilds the whole table and its indexes. InnoDB does it in place and lets reads and writes continue, " +
			"but it is slow and heavy on disk, and ALGORITHM and LOCK cannot be given to it. A table with a FULLTEXT index is rebuilt by copying. Run it when the table is quiet.",
	}
}
