package handler

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/apidiff"
	"github.com/excalibase/provisioning-poc/internal/migrationcheck"
)

const (
	codeAPIPrefix      = "api_"
	codeAPIUnchecked   = "api_unchecked"
	codeAPIUnavailable = "api_unavailable"
	severityNote       = "note"
)

// apiAdvice says which GraphQL fields and REST endpoints script would break.
// It is advisory: when the schema cannot be read, that is said as a note and
// the statement is left to run.
func (h *SchemaHandler) apiAdvice(r *http.Request, script string, mysql bool) []migrationcheck.Finding {
	req := apidiff.Request{Script: script, Dialect: apidiff.Postgres.In(schemaParam(r)),
		Source: apidiff.PostgresSource(h.introspector), Project: chi.URLParam(r, snapshotProjectParam)}
	if mysql {
		req.Dialect, req.Source = h.mysqlDialect(req.Project), h.mysql
	}
	req.Open = func() (*sql.DB, error) {
		_, db, err := h.catalogFor(r, false)
		return db, err
	}
	review, err := apidiff.Run(r.Context(), req)
	var advice []migrationcheck.Finding
	for _, finding := range review.Findings {
		advice = append(advice, migrationcheck.Finding{
			Code: codeAPIPrefix + finding.Kind, Severity: migrationcheck.SeverityBreaking, Statement: finding.Statement,
			Message: finding.Summary, GraphQL: finding.GraphQL, REST: finding.REST,
		})
	}
	for _, unread := range review.Unchecked {
		advice = append(advice, migrationcheck.Finding{
			Code: codeAPIUnchecked, Severity: severityNote, Statement: unread.Statement,
			Message: "Not checked against the GraphQL and REST API: " + unread.SQL,
		})
	}
	if err != nil {
		advice = append(advice, migrationcheck.Finding{
			Code: codeAPIUnavailable, Severity: severityNote,
			Message: "The schema could not be read, so what this breaks for API clients was not checked.",
		})
	}
	return advice
}

// mysqlDialect reads a MySQL project's SQL in its own database, so a name
// qualified with that database is ours and one qualified with another is not.
// A project with no database on record gets the dialect with no schema, which
// leaves every qualified name unchecked.
func (h *SchemaHandler) mysqlDialect(projectID string) apidiff.Dialect {
	if h.instances == nil {
		return apidiff.MySQL
	}
	inst, err := h.instances.FindByProjectID(projectID)
	if err != nil || inst == nil {
		return apidiff.MySQL
	}
	return apidiff.MySQL.In(inst.DatabaseName)
}

// maxImpactBody bounds a request for the API impact of a list of changes.
const maxImpactBody = 64 << 10

var errTrailingData = errors.New("data after the JSON object")

// APIImpact is the answer to "what would these changes break for API clients": the advice the SQL check
// gives, for changes sent as data, in the shape every surface reads. It only reads the catalogue.
type APIImpact struct {
	// Breaking is true when at least one change breaks a GraphQL field or REST endpoint.
	Breaking bool `json:"breaking"`
	// Checked is false when the schema could not be read: nothing is then claimed either way.
	Checked bool                     `json:"checked"`
	Advice  []migrationcheck.Finding `json:"advice"`
}

// decodeImpactBody reads exactly one JSON object: more than maxImpactBody is 413, and anything after the
// object is not a body this route reads.
func decodeImpactBody(w http.ResponseWriter, r *http.Request, into any) (int, bool) {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxImpactBody))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(into)
	if err == nil {
		err = decoder.Decode(&struct{}{})
		if errors.Is(err, io.EOF) {
			return 0, true
		}
		if err == nil {
			err = errTrailingData
		}
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return http.StatusRequestEntityTooLarge, false
	}
	return http.StatusBadRequest, false
}

// APIImpact is POST /api-impact. It writes each change as the statement it would run, reads the schema and
// says what breaks; it never runs a statement.
func (h *SchemaHandler) APIImpact(w http.ResponseWriter, r *http.Request) {
	project := chi.URLParam(r, snapshotProjectParam)
	engine, err := h.engineFor(project)
	if err != nil {
		h.handleDBError(w, err)
		return
	}
	var body struct {
		Changes []apidiff.Change `json:"changes"`
	}
	if status, ok := decodeImpactBody(w, r, &body); !ok {
		httpError(w, errInvalidBody, status)
		return
	}
	mysql := engine == migrationcheck.MySQL
	dialect := apidiff.Postgres.In(schemaParam(r))
	if mysql {
		dialect = h.mysqlDialect(project)
	}
	script, err := apidiff.Script(body.Changes, dialect)
	if err != nil {
		httpError(w, err.Error(), http.StatusBadRequest)
		return
	}
	advice := h.apiAdvice(r, script, mysql)
	out := APIImpact{Checked: true, Advice: advice}
	for _, finding := range advice {
		out.Breaking = out.Breaking || finding.Severity == migrationcheck.SeverityBreaking
		out.Checked = out.Checked && finding.Code != codeAPIUnavailable
	}
	if out.Advice == nil {
		out.Advice = []migrationcheck.Finding{}
	}
	writeJSON(w, out)
}
