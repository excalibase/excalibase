package handler

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/schema"
)

// An index refusal says what to change in the customer's own words, not Postgres's "relation" (EXC-1069).
func TestIndexRefusalsAreSaidPlainly(t *testing.T) {
	req := schema.CreateIndexRequest{Schema: "public", Table: "notes", Name: "notes_idx", Columns: []string{"title"}}
	for code, want := range map[pq.ErrorCode]struct {
		status int
		text   string
	}{
		"42P07": {http.StatusConflict, `an index or table named \"notes_idx\" already exists`},
		"42P01": {http.StatusBadRequest, `the table \"public.notes\" does not exist`},
	} {
		w := httptest.NewRecorder()
		writeIndexError(w, fmt.Errorf("create index: %w", &pq.Error{Code: code, Message: `relation "x" already exists`}), req)
		if w.Code != want.status || !strings.Contains(w.Body.String(), want.text) {
			t.Errorf("%s: %d %s, want %d %s", code, w.Code, w.Body, want.status, want.text)
		}
	}
	w := httptest.NewRecorder()
	writeIndexError(w, &pq.Error{Code: "42703", Message: `column "nope" does not exist`}, req)
	if w.Code >= http.StatusInternalServerError || !strings.Contains(w.Body.String(), "nope") {
		t.Errorf("another refusal keeps its own text: %d %s", w.Code, w.Body)
	}
}
