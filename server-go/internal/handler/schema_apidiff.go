package handler

import (
	"database/sql"
	"net/http"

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
	dialect, source := apidiff.Postgres.In(schemaParam(r)), apidiff.Source(h.introspector)
	if mysql {
		dialect, source = apidiff.MySQL, h.mysql
	}
	open := func() (*sql.DB, error) {
		_, db, err := h.catalogFor(r, false)
		return db, err
	}
	review, err := apidiff.Run(r.Context(), open, source, script, dialect)
	var advice []migrationcheck.Finding
	for _, finding := range review.Findings {
		advice = append(advice, migrationcheck.Finding{
			Code: codeAPIPrefix + finding.Kind, Severity: migrationcheck.SeverityBreaking,
			Message: finding.Summary, GraphQL: finding.GraphQL, REST: finding.REST,
		})
	}
	for _, statement := range review.Unchecked {
		advice = append(advice, migrationcheck.Finding{
			Code: codeAPIUnchecked, Severity: severityNote,
			Message: "Not checked against the GraphQL and REST API: " + statement,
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
