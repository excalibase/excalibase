package middleware

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRequireFunctions_AnswersAClearRefusalWhenNoRuntimeIsOffered(t *testing.T) {
	reached := false
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true })
	w := httptest.NewRecorder()

	RequireFunctions(false)(next).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/projects/p/functions/", nil))

	if reached {
		t.Fatal("the request reached a handler that needs a runtime")
	}
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", w.Code)
	}
	var body struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Error != "functions are not available on this install" || body.Code != "functions_unavailable" {
		t.Fatalf("body = %+v", body)
	}
}

func TestRequireFunctions_PassesThroughWhenARuntimeIsOffered(t *testing.T) {
	reached := false
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true })

	RequireFunctions(true)(next).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))

	if !reached {
		t.Fatal("the request was refused although functions are offered")
	}
}
