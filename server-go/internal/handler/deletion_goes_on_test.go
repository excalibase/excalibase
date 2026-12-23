package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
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

// "deletion" is what the platform files a deletion's own stop under; a caller naming it could schedule one.
func TestPauseRefusesTheDeletionReason(t *testing.T) {
	r, store, pauser, _ := setupPauseHandler(t)
	seedPausableProject(t, store)

	w := doRequest(r, "POST", "/api/provision/pause-db/pause", `{"reason":"deletion"}`)

	row, _ := store.FindByProjectID("pause-db")
	if w.Code != http.StatusBadRequest || row.Status != "ACTIVE" || pauser.paused {
		t.Fatalf("answer = %d %s, row = %s", w.Code, w.Body.String(), row.Status)
	}
}

func TestPauseDuringADeletionSaysWhy(t *testing.T) {
	r, store, _, _ := setupPauseHandler(t)
	seedPausableProject(t, store)
	row, _ := store.FindByProjectID("pause-db")
	at := time.Now()
	row.Status, row.PauseReason, row.DeletionScheduledAt = string(domain.StatusPausing), "deletion", &at
	if err := store.Update(row); err != nil {
		t.Fatal(err)
	}

	w := doRequest(r, "POST", "/api/provision/pause-db/pause", "")

	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), service.ErrDeletionUnderWay.Error()) {
		t.Fatalf("answer = %d %s", w.Code, w.Body.String())
	}
}

func TestACustomerReadsTheDeletionSentences(t *testing.T) {
	for _, sentence := range []string{service.DeletionContinuesNotice, service.DeletionDroppedReason} {
		if publicFailureMessage(sentence) != sentence {
			t.Errorf("withheld from the customer: %q", sentence)
		}
	}
}
