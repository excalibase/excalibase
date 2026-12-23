// Package platformsql marks the SQL the platform runs for itself.
//
// The marker is a comment right after the first keyword of a statement
// (SELECT /* excalibase:platform */ ...). It changes neither the meaning nor the
// plan of the statement. Its place is chosen so that it survives where the
// views read it:
//   - pg_stat_statements keeps comments (only constants become $n), but from
//     Postgres 18 it cuts a comment that comes BEFORE the statement; a comment
//     inside it stays (proved on 16, 17 and 18 by the integration tests);
//   - pg_stat_activity.query cuts the text at track_activity_query_size
//     (1024 bytes by default), so the marker must sit near the start.
//
// The Slow queries and Running queries views use it to leave the platform's own
// catalog reads out of what a customer sees, while the statements the customer
// runs through the same database role (Studio SQL, the API engine) stay listed.
package platformsql

import (
	"strconv"
	"strings"
)

// Marker is the comment every statement the platform issues for itself carries.
const Marker = "/* excalibase:platform */"

// SearchWindow is how far into a statement the views look for Marker, white
// space aside. The SQL filters use the same number (service.notPlatformStatement).
const SearchWindow = 64

// IsMarked reports whether a statement text carries Marker near its start.
func IsMarked(statement string) bool {
	text := strings.TrimLeft(statement, " \t\r\n")
	if len(text) > SearchWindow {
		text = text[:SearchWindow]
	}
	return strings.Contains(text, Marker)
}

// UnmarkedSQL is a SQL condition, true when the statement text in column does
// not carry Marker near its start. The marker sits just after the first
// keyword, because Postgres 18 cuts a comment in front of a statement out of
// pg_stat_statements' text; pg_stat_activity keeps leading white space, so it
// is skipped.
func UnmarkedSQL(column string) string {
	return "NOT coalesce(strpos(left(ltrim(" + column + ", E' \\t\\r\\n'), " + strconv.Itoa(SearchWindow) + "), '" +
		strings.ReplaceAll(Marker, "'", "''") + "') > 0, false)"
}
