package handler

import (
	"database/sql"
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
