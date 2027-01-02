package handler

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// Our database came back older than the work done: the order stands in it again, though the owner was released since.
func TestOrgDelete_NothingGoesWhileOurDatabaseIsOlder(t *testing.T) {
	for name, gate := range map[string]func(context.Context) (bool, error){
		"older":     func(context.Context) (bool, error) { return true, nil },
		"not known": func(context.Context) (bool, error) { return false, errors.New("no answer") },
	} {
		w := newOrderWorld()
		w.store.insts = map[string]*domain.DatabaseInstance{}
		h, _ := w.server(t)
		h.provSvc.SetRemovalGate(gate)
		h.FinishOrgDeletes(context.Background())
		if w.orgs.deleted || len(w.sus.closures) != 0 {
			t.Errorf("%s: org deleted %v, mails %v", name, w.orgs.deleted, w.sus.closures)
		}
		h.provSvc.SetRemovalGate(nil)
		h.FinishOrgDeletes(context.Background())
		w.finished(t)
	}
}
