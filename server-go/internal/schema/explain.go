package schema

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ExplainTimeout bounds planning. A plan is asked for to see why a statement is slow, and a statement that
// cannot even be planned quickly is answer enough.
const ExplainTimeout = 5 * time.Second

const (
	explainPlain   = "EXPLAIN (FORMAT TEXT) "
	explainGeneric = "EXPLAIN (GENERIC_PLAN, FORMAT TEXT) "
)

var (
	leadingNoise  = regexp.MustCompile(`^(?:\s+|--[^\n]*\n?|/\*.*?\*/|\()+`)
	startsExplain = regexp.MustCompile(`(?i)^explain\b`)
	parameterRef  = regexp.MustCompile(`\$[0-9]+`)
)

// explainPrefix is the EXPLAIN the statement is planned under, or the reason it is refused. Only the plain form
// is ever built: ANALYZE would run the statement, so a statement that names EXPLAIN itself is refused rather than
// trusted to leave it out. A statement with $1 style parameters takes GENERIC_PLAN.
func explainPrefix(query string) (prefix, refusal string) {
	if strings.TrimSpace(query) == "" {
		return "", "give the statement to plan"
	}
	if len(query) > MaxReadOnlySQL {
		return "", "the statement is too long"
	}
	if startsExplain.MatchString(leadingNoise.ReplaceAllString(query, "")) {
		return "", "give the statement itself, not EXPLAIN of it"
	}
	if name := sideEffectCall(query); name != "" {
		return "", fmt.Sprintf("the statement may not call %s", name)
	}
	if parameterRef.MatchString(quotedText.ReplaceAllString(query, " ")) {
		return explainGeneric, ""
	}
	return explainPlain, ""
}

// ExplainQuery plans one statement without running it, as the role db opens as. The plan is built in a read-only
// transaction that is always rolled back, on a connection thrown away afterwards, under a short timeout: planning
// can call IMMUTABLE functions, so nothing here relies on EXPLAIN being inert. A second statement is refused by
// the prepare. The plan can carry literals from the caller's own input and is never logged.
func (i *Introspector) ExplainQuery(ctx context.Context, db *sql.DB, query string) QueryResult {
	prefix, refusal := explainPrefix(query)
	if refusal != "" {
		return QueryResult{Error: refusal}
	}
	ctx, cancel := context.WithTimeout(ctx, ExplainTimeout+cancelGrace)
	defer cancel()
	conn, err := db.Conn(ctx)
	if err != nil {
		return QueryResult{Error: userMessage(fmt.Errorf(openConnectionFormat, err))}
	}
	defer discard(conn)
	if prefix == explainGeneric && !genericPlanAvailable(ctx, conn) {
		return QueryResult{Error: "a statement with $1 parameters needs PostgreSQL 16 or later to be planned"}
	}
	return i.readOnlyFor(ctx, conn, prefix+query, ExplainTimeout, genericArguments(prefix, query)...)
}

// genericPlanMinVersion is the first server whose EXPLAIN takes GENERIC_PLAN (16).
const genericPlanMinVersion = 160000

// genericPlanAvailable reads the server's version instead of guessing it from an error: a typo in a statement must
// not be told it needs PostgreSQL 16.
func genericPlanAvailable(ctx context.Context, conn *sql.Conn) bool {
	var version int
	if err := conn.QueryRowContext(ctx, "SELECT /* excalibase:platform */ current_setting('server_version_num')::int").Scan(&version); err != nil {
		return false
	}
	return version >= genericPlanMinVersion
}

// genericArguments are the NULLs a generic plan is asked for with: the server plans without looking at them, but
// the prepared statement wants one per parameter.
func genericArguments(prefix, query string) []any {
	if prefix != explainGeneric {
		return nil
	}
	highest := 0
	for _, ref := range parameterRef.FindAllString(quotedText.ReplaceAllString(query, " "), -1) {
		if number, err := strconv.Atoi(ref[1:]); err == nil && number > highest && number <= maxGenericParameters {
			highest = number
		}
	}
	return make([]any, highest)
}

// maxGenericParameters bounds how many parameters a generic plan is prepared for.
const maxGenericParameters = 100
