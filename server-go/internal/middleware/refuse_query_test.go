package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRefuseQueryMethod(t *testing.T) {
	for method, want := range map[string]int{"QUERY": http.StatusMethodNotAllowed, http.MethodGet: http.StatusNoContent, http.MethodPost: http.StatusNoContent} {
		reached := false
		next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			reached = true
			w.WriteHeader(http.StatusNoContent)
		})
		w := httptest.NewRecorder()
		RefuseQueryMethod(next).ServeHTTP(w, httptest.NewRequest(method, "/anything", nil))
		if w.Code != want || reached != (want == http.StatusNoContent) {
			t.Errorf("%s: answered %d (want %d), reached the route: %v", method, w.Code, want, reached)
		}
	}
}
