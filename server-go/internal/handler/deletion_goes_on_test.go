package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1212: a DELETE the platform finishes by itself is answered so, not as "was not deleted".

// halfPausingStub records the pause, then fails, as a cluster call cut after the pause was recorded does.
type halfPausingStub struct{ pausingStub }

func (p *halfPausingStub) PauseForDeletion(_ context.Context, projectID string, _ func(context.Context) error) error {
	inst, _ := p.store.FindByProjectID(projectID)
	inst.Status, inst.PauseReason = string(domain.StatusPausing), "deletion"
	if err := p.store.Update(inst); err != nil {
		return err
	}
	return errors.New("connection reset by peer")
}

func TestDeleteThatTheSweepFinishesSaysTheDeletionGoesOn(t *testing.T) {
	stub := &halfPausingStub{}
	r, store := graceRouter(t, stub)
	stub.store = store

	w := doRequest(r, "DELETE", "/api/provision/"+graceHandlerProject, "")

	var body map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if w.Code != http.StatusAccepted || body["status"] != string(domain.StatusPausing) || body["deletionContinues"] != true {
		t.Fatalf("answer = %d %s", w.Code, w.Body.String())
	}
}
