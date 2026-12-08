package migrationcheck

import (
	"regexp"
	"strings"
)

var (
	createTableStmt = regexp.MustCompile(`(?is)^\s*create\s+(?:(?:global\s+|local\s+)?(?:temp|temporary)\s+|unlogged\s+)?table\s+(if\s+not\s+exists\s+)?(` + tableName + `)`)
	indexTarget     = regexp.MustCompile(`(?is)^\s*create\s+(?:(?:unique|fulltext|spatial)\s+)?index\s+(?:concurrently\s+)?(?:if\s+not\s+exists\s+)?(?:` + tableName + `\s+)?on\s+(?:only\s+)?(` + tableName + `)`)
	alterTarget     = regexp.MustCompile(`(?is)^\s*alter\s+table\s+(?:if\s+exists\s+)?(?:only\s+)?(` + tableName + `)`)
)

// tableName is a table as written: bare or quoted, with an optional schema.
const tableName = "(?:\"[^\"]+\"|`[^`]+`|[A-Za-z_][\\w$]*)(?:\\.(?:\"[^\"]+\"|`[^`]+`|[A-Za-z_][\\w$]*))?"

// normalTable is a table name compared as written, ignoring case and quotes. A schema is kept: a name given with
// and without one is never taken for the same table.
func normalTable(name string) string {
	return strings.ToLower(strings.NewReplacer(`"`, "", "`", "").Replace(name))
}

// noteCreatedTable records the table a CREATE TABLE makes. IF NOT EXISTS may name a table that is already there,
// so it records nothing.
func noteCreatedTable(masked string, created map[string]bool) {
	if match := createTableStmt.FindStringSubmatch(masked); match != nil && match[1] == "" {
		created[normalTable(match[2])] = true
	}
}

// withoutNewTableLocks drops the lock findings on a table an earlier statement of the script created. The script
// runs in one transaction, so no other session can see that table, let alone wait on it. A break is still said.
func withoutNewTableLocks(found []Finding, masked string, created map[string]bool) []Finding {
	if len(created) == 0 || len(found) == 0 {
		return found
	}
	target := ""
	if match := indexTarget.FindStringSubmatch(masked); match != nil {
		target = match[1]
	} else if match := alterTarget.FindStringSubmatch(masked); match != nil {
		target = match[1]
	}
	if target == "" || !created[normalTable(target)] {
		return found
	}
	kept := found[:0:0]
	for _, finding := range found {
		if finding.Severity != SeverityLock {
			kept = append(kept, finding)
		}
	}
	return kept
}
