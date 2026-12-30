package handler

import (
	"net/http"
	"strings"
	"testing"
)

// EXC-1399: the fields of a live collection are changed by one call.
func TestTheFieldsOfALiveCollectionAreChangedInPlace(t *testing.T) {
	r := collectionsRouter(t, true)
	orders := collectionsPath + "/orders"
	if w := serveMongo(r, http.MethodPatch, orders, `{"add":{"total":"int"}}`); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "not switched on") {
		t.Fatalf("not live: %d %s", w.Code, w.Body.String())
	}
	if w := serveMongo(r, http.MethodPut, orders, `{"fields":{"owner":"string"}}`); w.Code != http.StatusOK {
		t.Fatalf("on: %d %s", w.Code, w.Body.String())
	}
	w := serveMongo(r, http.MethodPatch, orders, `{"add":{"total":"int"}}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"total":"int"`) || !strings.Contains(w.Body.String(), `"owner":"string"`) {
		t.Fatalf("add: %d %s", w.Code, w.Body.String())
	}
	for body, want := range map[string]int{`{"add":{"total":"string"}}`: http.StatusConflict, `{}`: http.StatusBadRequest,
		strings.Repeat(" ", 300<<10): http.StatusRequestEntityTooLarge} {
		if w := serveMongo(r, http.MethodPatch, orders, body); w.Code != want {
			t.Errorf("%.40q: %d %s, want %d", body, w.Code, w.Body.String(), want)
		}
	}
}
