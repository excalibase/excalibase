package handler

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/migrationcheck"
	"github.com/excalibase/provisioning-poc/internal/schema"
	"github.com/go-chi/chi/v5"
)

// --- Query Execution ---

func (h *SchemaHandler) ExecuteDDL(w http.ResponseWriter, r *http.Request) {
	catalog, db, err := h.catalogFor(r, true)
	if err != nil {
		h.handleDBError(w, err)
		return
	}
	var body struct {
		SQL string `json:"sql"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httpError(w, errInvalidBody, http.StatusBadRequest)
		return
	}
	advice := h.adviceFor(r, body.SQL)
	result := catalog.ExecuteDDL(r.Context(), db, body.SQL)
	result.Advice, result.SafeSQL = adviceAfterRun(body.SQL, advice, ranOutcome(result.Success, result.ServerRefused))
	writeJSON(w, result)
}

// CheckSQL is POST /check: it reads the statement for what it would lock or
// break and runs nothing. It is its own route so it sits outside the group
// that announces a schema change after every accepted write.
func (h *SchemaHandler) CheckSQL(w http.ResponseWriter, r *http.Request) {
	engine, err := h.engineFor(chi.URLParam(r, snapshotProjectParam))
	if err != nil {
		h.handleDBError(w, err)
		return
	}
	query, ok := readQuery(w, r)
	if !ok {
		return
	}
	advice := h.adviceIn(r, engine, query)
	writeJSON(w, schema.QueryResult{Advice: advice, SafeQuery: migrationcheck.SafeScript(query, advice)})
}

// readQuery is the body's query, or false once the request has been refused.
func readQuery(w http.ResponseWriter, r *http.Request) (string, bool) {
	var body struct {
		Query string `json:"query"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httpError(w, errInvalidBody, http.StatusBadRequest)
		return "", false
	}
	if body.Query == "" {
		httpError(w, errQueryRequired, http.StatusBadRequest)
		return "", false
	}
	return body.Query, true
}

// ExecuteQuery is POST /query: it runs the statement as written and returns
// beside the answer what it would lock or break.
func (h *SchemaHandler) ExecuteQuery(w http.ResponseWriter, r *http.Request) {
	catalog, db, err := h.catalogFor(r, true)
	if err != nil {
		h.handleDBError(w, err)
		return
	}
	query, ok := readQuery(w, r)
	if !ok {
		return
	}
	// Advice is read before the statement runs: the API diff compares the schema as it is now.
	advice := h.adviceFor(r, query)
	result := catalog.ExecuteQuery(r.Context(), db, query)
	result.Advice, result.SafeQuery = adviceAfterRun(query, advice, ranOutcome(result.Error == "", result.ServerRefused))
	writeJSON(w, result)
}

// ranOutcome is what a run's answer says of the statement: it applied, the server refused it, or it is unknown.
func ranOutcome(applied, serverRefused bool) migrationcheck.Outcome {
	switch {
	case applied:
		return migrationcheck.OutcomeRan
	case serverRefused:
		return migrationcheck.OutcomeRefused
	default:
		return migrationcheck.OutcomeUnknown
	}
}

// adviceAfterRun is the advice and rewritten script to hand back once the statement has run. The warning always stays;
// the offer to run it as a batched backfill, and a rewritten script that holds a bulk data change, stay only when the
// server refused a script of one statement, because anything else may have applied and running it again could apply it
// twice (EXC-973).
func adviceAfterRun(script string, advice []migrationcheck.Finding, outcome migrationcheck.Outcome) ([]migrationcheck.Finding, string) {
	settled := migrationcheck.ForOutcome(advice, outcome)
	return settled, migrationcheck.SafeScriptAfter(script, settled, outcome)
}

// adviceFor reads script as its project's engine does. A project whose
// engine cannot be read gets no advice: the run itself reports that.
func (h *SchemaHandler) adviceFor(r *http.Request, script string) []migrationcheck.Finding {
	engine, err := h.engineFor(chi.URLParam(r, snapshotProjectParam))
	if err != nil {
		return nil
	}
	return h.adviceIn(r, engine, script)
}

// adviceIn is what script would lock or break, then which GraphQL fields and
// REST endpoints it would break. It runs nothing.
func (h *SchemaHandler) adviceIn(r *http.Request, engine migrationcheck.Engine, script string) []migrationcheck.Finding {
	return append(migrationcheck.AnalyzeWith(engine, script, migrationcheck.Options{OfferBackfill: h.offersBackfill != nil && h.offersBackfill()}), h.apiAdvice(r, script, engine == migrationcheck.MySQL)...)
}

// engineFor is the dialect a project's SQL is read in. An invalid id or a
// project the store does not hold fails as a run would.
func (h *SchemaHandler) engineFor(projectID string) (migrationcheck.Engine, error) {
	if !isValidID(projectID) {
		return "", errInvalidProjectID
	}
	if h.instances == nil {
		return migrationcheck.Postgres, nil
	}
	inst, err := h.instances.FindByProjectID(projectID)
	if err != nil {
		return "", fmt.Errorf("read project %s: %w", projectID, err)
	}
	if inst == nil {
		return "", fmt.Errorf("unknown project %s", projectID)
	}
	if inst.DBType == domain.MySQL {
		return migrationcheck.MySQL, nil
	}
	return migrationcheck.Postgres, nil
}

// ExplainQuery is POST /explain: the plan of one statement, never run. It is planned as the role POST /query runs
// as, in a read-only transaction that is rolled back (EXC-739). MySQL is not covered.
func (h *SchemaHandler) ExplainQuery(w http.ResponseWriter, r *http.Request) {
	mysqlProject, err := h.isMySQL(chi.URLParam(r, projectParam))
	if err != nil {
		h.handleDBError(w, err)
		return
	}
	if mysqlProject {
		httpError(w, "plans are shown for PostgreSQL projects only", http.StatusConflict)
		return
	}
	query, ok := readQuery(w, r)
	if !ok {
		return
	}
	_, db, err := h.catalogFor(r, true)
	if err != nil {
		h.handleDBError(w, err)
		return
	}
	writeJSON(w, h.introspector.ExplainQuery(r.Context(), db, query))
}

// ExecuteReadOnlyQuery is GET /query: one statement in a read-only
// transaction, so a read-only token can query without being able to write.
// A sign-in session is refused: Studio runs SQL with POST, and a GET that a
// same-site page could trigger with the cookie must not run SQL at all.
func (h *SchemaHandler) ExecuteReadOnlyQuery(w http.ResponseWriter, r *http.Request) {
	if auth.IsSessionToken(auth.GetToken(r.Context())) {
		httpError(w, "read-only SQL takes a personal access token", http.StatusForbidden)
		return
	}
	query := r.URL.Query().Get("sql")
	if query == "" {
		httpError(w, "sql is required", http.StatusBadRequest)
		return
	}
	if len(query) > schema.MaxReadOnlySQL {
		httpError(w, "sql is too long", http.StatusRequestURITooLong)
		return
	}
	catalog, db, err := h.catalogFor(r, false)
	if err != nil {
		h.handleDBError(w, err)
		return
	}
	writeJSON(w, catalog.ExecuteReadOnlyQuery(r.Context(), db, query))
}

func (h *SchemaHandler) TestConnection(w http.ResponseWriter, r *http.Request) {
	projectId := chi.URLParam(r, "projectId")
	catalog, db, err := h.catalogFor(r, false)
	if err != nil {
		h.handleDBError(w, err)
		return
	}
	connected := catalog.TestConnection(r.Context(), db)
	writeJSON(w, map[string]interface{}{
		"connected": connected,
		"projectId": projectId,
	})
}
