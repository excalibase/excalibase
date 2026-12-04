package storage

import (
	"fmt"
	"log"
	"sync"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// InfraNamesObserver hears, on every read, which databases have their stored
// infra names and which do not.
type InfraNamesObserver interface {
	Missing(projectID string)
	Present(projectID string)
}

// NamelessProjectLister names the databases of an org that reads skip for want
// of stored infra names. A teardown must count them as not done instead of
// treating them as absent.
type NamelessProjectLister interface {
	NamelessProjectIDs(orgID string) ([]string, error)
}

// RequireInfraNames refuses an instance that has no stored infra names. Every
// object name is built from them, so serving such a row would build the name
// of no database. The failure is loud: it is logged with the database id and
// reported to the observer (the platform wires an admin alert to it).
func RequireInfraNames(inst *domain.DatabaseInstance, observer InfraNamesObserver) error {
	if err := inst.Infra.Validate(); err != nil {
		log.Printf("ERROR: database %s has no stored infrastructure names; it is not served until they are restored", inst.ProjectID)
		if observer != nil {
			observer.Missing(inst.ProjectID)
		}
		return fmt.Errorf("database %s: %w", inst.ProjectID, err)
	}
	if observer != nil {
		observer.Present(inst.ProjectID)
	}
	return nil
}

// ServableInstances drops the rows RequireInfraNames refuses, so one bad row
// cannot stop a sweep over every other database. Each dropped row is logged
// and reported by id.
func ServableInstances(rows []*domain.DatabaseInstance, observer InfraNamesObserver) []*domain.DatabaseInstance {
	servable := make([]*domain.DatabaseInstance, 0, len(rows))
	for _, inst := range rows {
		if RequireInfraNames(inst, observer) == nil {
			servable = append(servable, inst)
		}
	}
	return servable
}

// InfraNamesWatch passes what reads find to an observer that may be installed
// after the first reads happen: a database found nameless before that is
// remembered and reported the moment the observer arrives.
type InfraNamesWatch struct {
	mu       sync.Mutex
	observer InfraNamesObserver
	pending  map[string]bool
}

// Observe installs the observer and replays what was found before it.
func (w *InfraNamesWatch) Observe(observer InfraNamesObserver) {
	w.mu.Lock()
	w.observer = observer
	replay := w.pending
	w.pending = nil
	w.mu.Unlock()
	for projectID := range replay {
		observer.Missing(projectID)
	}
}

func (w *InfraNamesWatch) Missing(projectID string) {
	w.mu.Lock()
	observer := w.observer
	if observer == nil {
		if w.pending == nil {
			w.pending = map[string]bool{}
		}
		w.pending[projectID] = true
	}
	w.mu.Unlock()
	if observer != nil {
		observer.Missing(projectID)
	}
}

func (w *InfraNamesWatch) Present(projectID string) {
	w.mu.Lock()
	observer := w.observer
	delete(w.pending, projectID)
	w.mu.Unlock()
	if observer != nil {
		observer.Present(projectID)
	}
}
