package migrationcheck

import (
	"regexp"
	"strings"
)

// splitActions cuts the text after ALTER TABLE <name> at its top-level commas: one string per action.
func splitActions(masked string) []string {
	var actions []string
	depth, start := 0, 0
	for index := 0; index < len(masked); index++ {
		switch masked[index] {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				actions = append(actions, masked[start:index])
				start = index + 1
			}
		}
	}
	return append(actions, masked[start:])
}

var (
	pgActionAfterPrefix = regexp.MustCompile(`(?is)^\s*drop\s+(?:column\s+)?(?:if\s+exists\s+)?(\w+|"[^"]+")`)
	pgAddColumnAction   = regexp.MustCompile(`(?is)^\s*add\s+(column\s+)?(?:if\s+not\s+exists\s+)?(\w+|"[^"]+")`)
	mysqlDropAction     = regexp.MustCompile("(?is)^\\s*drop\\s+(?:column\\s+)?(?:if\\s+exists\\s+)?(\\w+|`[^`]+`)")
)

// pgNotAColumn are the words that follow DROP or ADD when the action is about something other than a column.
var pgNotAColumn = map[string]bool{"constraint": true, "unique": true, "primary": true, "foreign": true, "check": true, "exclude": true}

// mysqlNotAColumn are the objects MySQL's DROP and ADD name besides a column.
var mysqlNotAColumn = map[string]bool{"index": true, "key": true, "primary": true, "foreign": true, "check": true, "constraint": true, "partition": true}

// dropsColumn is whether an ALTER TABLE drops a column, with or without the optional COLUMN keyword.
func dropsColumn(masked string, prefix *regexp.Regexp, notAColumn map[string]bool) bool {
	loc := alterTable.FindStringIndex(masked)
	if loc == nil {
		return false
	}
	for _, action := range splitActions(masked[loc[1]:]) {
		match := prefix.FindStringSubmatch(action)
		if match == nil {
			continue
		}
		word := strings.ToLower(match[len(match)-1])
		if !notAColumn[word] || strings.Contains(strings.ToLower(match[0]), "column") {
			return true
		}
	}
	return false
}

// addedColumns are the ADD COLUMN actions of an ALTER TABLE with several actions.
func addedColumns(masked string) []string {
	loc := alterTable.FindStringIndex(masked)
	if loc == nil {
		return nil
	}
	var columns []string
	for _, action := range splitActions(masked[loc[1]:]) {
		match := pgAddColumnAction.FindStringSubmatchIndex(action)
		if match == nil {
			continue
		}
		word := strings.ToLower(action[match[4]:match[5]])
		if pgNotAColumn[word] && match[2] < 0 {
			continue
		}
		columns = append(columns, action)
	}
	return columns
}
