package handler

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/service"
)

// A full cluster is something the caller can be told: adding a database says it,
// as creating a project does, instead of a server error with no reason.
func TestWriteProjectCreationError_NoCapacityIsSaidToTheCaller(t *testing.T) {
	w := httptest.NewRecorder()

	handled := writeProjectCreationError(w, fmt.Errorf("add database: %w", service.ErrNotEnoughCapacity))

	if !handled || w.Code != http.StatusBadRequest {
		t.Fatalf("handled=%v status=%d, want a 400", handled, w.Code)
	}
	if !strings.Contains(w.Body.String(), "not enough capacity") {
		t.Errorf("body %q does not say why", w.Body.String())
	}
}
