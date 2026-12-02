package handler

import (
	"encoding/json"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/auth"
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
		httpError(w, "invalid request body", http.StatusBadRequest)
		return
	}
	result := catalog.ExecuteDDL(r.Context(), db, body.SQL)
	result.Advice = h.adviceFor(r, body.SQL)
	result.SafeSQL = migrationcheck.SafeScript(body.SQL, result.Advice)
	writeJSON(w, result)
}

// ExecuteQuery is POST /query. With check set it only reads the statement
// for what it would lock or break and runs nothing; otherwise it runs the
// statement as written and returns the same advice beside the answer.
func (h *SchemaHandler) ExecuteQuery(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Query string `json:"query"`
		Check bool   `json:"check"`
	}
	decodeErr := json.NewDecoder(r.Body).Decode(&body)
	if decodeErr == nil && body.Check && body.Query != "" {
		advice := h.adviceFor(r, body.Query)
		writeJSON(w, schema.QueryResult{Advice: advice, SafeQuery: migrationcheck.SafeScript(body.Query, advice)})
		return
	}
	catalog, db, err := h.catalogFor(r, true)
	if err != nil {
		h.handleDBError(w, err)
		return
	}
	if decodeErr != nil {
		httpError(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if body.Query == "" {
		httpError(w, "query is required", http.StatusBadRequest)
		return
	}
	result := catalog.ExecuteQuery(r.Context(), db, body.Query)
	result.Advice = h.adviceFor(r, body.Query)
	result.SafeQuery = migrationcheck.SafeScript(body.Query, result.Advice)
	writeJSON(w, result)
}

// adviceFor reads script as its project's engine does. A project whose
// engine cannot be read gets no advice: the run itself reports that.
func (h *SchemaHandler) adviceFor(r *http.Request, script string) []migrationcheck.Finding {
	engine := migrationcheck.Postgres
	if mysql, err := h.isMySQL(chi.URLParam(r, snapshotProjectParam)); err != nil {
		return nil
	} else if mysql {
		engine = migrationcheck.MySQL
	}
	return migrationcheck.Analyze(engine, script)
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
