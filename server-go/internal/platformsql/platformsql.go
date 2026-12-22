// Package platformsql marks the SQL the platform runs for itself.
//
// The marker is a comment at the very start of a statement. It changes neither
// the meaning nor the plan of the statement, and pg_stat_statements keeps it in
// the stored text (constants are replaced by $n, comments are not). The Slow
// queries and Running queries views use it to leave the platform's own catalog
// reads out of what a customer sees, while the statements the customer runs
// through the same database role (Studio SQL, the API engine) stay listed.
package platformsql

import "strings"

// Marker opens every statement the platform issues for itself.
const Marker = "/* excalibase:platform */"

// IsMarked reports whether a statement text begins with Marker, leading
// whitespace aside.
func IsMarked(statement string) bool {
	return strings.HasPrefix(strings.TrimLeft(statement, " \t\r\n"), Marker)
}
