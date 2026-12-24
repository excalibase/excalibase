package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
)

func TestARestoreRefusedForRoomIsAnsweredInTheRestoresWords(t *testing.T) {
	cases := map[string]struct {
		cause  error
		status int
	}{
		"cpu or memory":  {service.ErrNotEnoughCapacity, http.StatusBadRequest},
		"pod slots":      {service.ErrNoPodSlots, http.StatusServiceUnavailable},
		"storage budget": {&storagebudget.ExceededError{}, http.StatusConflict},
		"too few nodes":  {&service.NotEnoughNodesError{Instances: 3, Nodes: 1}, http.StatusConflict},
	}
	for name, c := range cases {
		w := httptest.NewRecorder()
		if !writeProjectCreationError(w, service.AsRestoreRefusal(c.cause)) {
			t.Fatalf("%s: not answered", name)
		}
		var body struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if body.Error != domain.MsgNoRoomToRestore || w.Code != c.status {
			t.Errorf("%s: %d %q, want %d and the restore's sentence", name, w.Code, body.Error, c.status)
		}
	}
}
