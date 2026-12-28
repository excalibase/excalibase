package handler

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
)

// EXC-1376: every API answer for a refused new database or refused copies says what was asked for, also
// where the service wrapped the refusal, and keeps the status it had.
func TestTheAPIAnswersARefusalWithWhatWasAsked(t *testing.T) {
	const asked = "3 copies of a database on the standard plan"
	writers := map[string]func(w *httptest.ResponseRecorder, err error){
		"create": func(w *httptest.ResponseRecorder, err error) { writeProjectCreationError(w, err) },
		"add":    func(w *httptest.ResponseRecorder, err error) { writeAddDatabaseError(w, "p1", err) },
		"retry":  func(w *httptest.ResponseRecorder, err error) { writeRetryError(w, "p1", err) },
		"copies": func(w *httptest.ResponseRecorder, err error) { writeClusterChangeError(w, "p1", "copies change", err) },
	}
	causes := map[string]struct {
		cause  error
		status map[string]int
	}{
		"storage budget": {&storagebudget.ExceededError{What: "node-7 50Gi"}, map[string]int{"create": 409, "add": 409, "retry": 409, "copies": 409}},
		"cpu or memory":  {service.ErrNotEnoughCapacity, map[string]int{"create": 400, "add": 400, "retry": 400}},
		"pod slots":      {service.ErrNoPodSlots, map[string]int{"create": 503, "add": 503, "retry": 503}},
		"plan room":      {service.ErrPlanDoesNotFit, map[string]int{"copies": 409}},
		"too few nodes":  {&service.NotEnoughNodesError{Instances: 3, Nodes: 2}, map[string]int{"create": 409, "add": 409, "copies": 409}},
	}
	for name, c := range causes {
		for writer, status := range c.status {
			t.Run(writer+"/"+name, func(t *testing.T) {
				w := httptest.NewRecorder()
				writers[writer](w, fmt.Errorf("change the database on node-7: %w", service.NoRoomFor(asked, c.cause)))
				want := fmt.Sprintf(`{"error":%q,"status":%d}`, domain.NoRoom(asked), status)
				if w.Code != status || strings.TrimSpace(w.Body.String()) != want {
					t.Errorf("%d %s, want %d %s", w.Code, w.Body.String(), status, want)
				}
				if w.Code == http.StatusInternalServerError {
					t.Error("a refusal answered as our failure")
				}
			})
		}
	}
}
