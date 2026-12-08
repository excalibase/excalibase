package migrationcheck

import (
	"regexp"
	"strings"
)

var (
	mysqlAlter     = regexp.MustCompile("(?is)^\\s*alter\\s+table\\s+(?:`[^`]+`|[\\w$.]+)\\s+")
	mysqlCreateIdx = regexp.MustCompile(`(?is)^\s*create\s+((?:unique|fulltext|spatial)\s+)?index\b`)
	algorithm      = regexp.MustCompile(`(?is)\balgorithm\s*=`)
	mysqlBreaking  = regexp.MustCompile(`(?is)\bdrop\s+column\b|\brename\s+column\b|\brename\s+(?:to|as)\b`)
	autoIncrement  = regexp.MustCompile(`(?is)\badd\s+(?:column\s+)?.*\bauto_increment\b`)
	addFulltext    = regexp.MustCompile(`(?is)\badd\s+fulltext\b`)
	addColumnOnly  = regexp.MustCompile(`(?is)^add\s+(?:column\s+)?[^\s]`)
	addIndexLike   = regexp.MustCompile(`(?is)^add\s+(?:unique\s+|fulltext\s+|spatial\s+)?(?:index|key|constraint|primary|foreign|check|unique)\b`)
)

func checkMySQL(s statement) []Finding {
	if dropTable.MatchString(s.masked) {
		return []Finding{mysqlBreakingFinding()}
	}
	if idx := mysqlCreateIdx.FindStringSubmatch(s.masked); idx != nil {
		return mysqlIndex(s, idx[1])
	}
	if optimize.MatchString(s.masked) {
		return []Finding{mysqlOptimizeFinding()}
	}
	prefix := mysqlAlter.FindString(s.masked)
	if prefix == "" {
		return nil
	}
	actions := strings.TrimSpace(s.masked[len(prefix):])
	if mysqlBreaking.MatchString(s.masked) || mysqlRenamesColumn(s.masked) || dropsColumn(s.masked, mysqlDropAction, mysqlNotAColumn) {
		return []Finding{mysqlBreakingFinding()}
	}
	if found := mysqlOnlineRules(s); found != nil {
		return found
	}
	switch {
	case autoIncrement.MatchString(s.masked) || addFulltext.MatchString(s.masked):
		return []Finding{mysqlBlocksWrites()}
	case algorithm.MatchString(s.masked):
		return nil
	}
	return []Finding{mysqlUnnamed(s, instantAdd(actions, s.masked))}
}

func mysqlIndex(s statement, kind string) []Finding {
	if strings.TrimSpace(strings.ToLower(kind)) == "fulltext" {
		return []Finding{mysqlBlocksWrites()}
	}
	if algorithm.MatchString(s.masked) {
		return nil
	}
	finding := mysqlUnnamed(s, false)
	finding.SafeSQL = s.withSuffix(" ALGORITHM=INPLACE LOCK=NONE")
	return []Finding{finding}
}

// instantAdd says the statement only adds one column, which MySQL can do
// by changing the table's definition alone.
func instantAdd(actions, masked string) bool {
	return !hasTopLevelComma(masked) && addColumnOnly.MatchString(actions) && !addIndexLike.MatchString(actions)
}

func mysqlUnnamed(s statement, instant bool) Finding {
	options := ", ALGORITHM=INPLACE, LOCK=NONE"
	if instant {
		options = ", ALGORITHM=INSTANT"
	}
	return Finding{
		Code: CodeMySQLNoAlgorithm, Severity: SeverityLock,
		Message: "This ALTER does not name an ALGORITHM, so MySQL may copy the whole table and block writes. " +
			"Naming one makes MySQL refuse the statement instead of copying.",
		SafeSQL: s.withSuffix(options),
	}
}

func mysqlBlocksWrites() Finding {
	return Finding{
		Code: CodeMySQLBlocksWrites, Severity: SeverityLock,
		Message: "Adding an AUTO_INCREMENT column or a FULLTEXT index does not allow concurrent writes in MySQL: " +
			"it needs at least a shared lock while it runs. Run it when the table is quiet.",
	}
}

func mysqlBreakingFinding() Finding {
	return Finding{
		Code: CodeBreaking, Severity: SeverityBreaking,
		Message: "Dropping, renaming or changing a column or table breaks every query and deployed version that still uses " +
			"the old definition. Add the new one, move the application over, and drop the old one only once nothing reads it.",
	}
}
