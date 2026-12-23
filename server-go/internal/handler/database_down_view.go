package handler

import (
	"context"
	"log"
	"slices"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

type projectMarks struct {
	// suspendedOrgs names the orgs whose owner is suspended (EXC-757); nil → no marker.
	suspendedOrgs SuspendedOrgsLookup
	// databaseStates names the databases that are down or unknown (EXC-1202); nil → no marker.
	databaseStates DatabaseStatesLookup
}

// DatabaseStatesLookup is each database that does not show as running: down, or unknown (EXC-1202).
type DatabaseStatesLookup func(ctx context.Context) (map[string]string, error)

// SetDatabaseStates wires the database states into the project reads. Optional.
func (h *ProvisioningHandler) SetDatabaseStates(lookup DatabaseStatesLookup) {
	h.databaseStates = lookup
}

// SetDatabaseStates wires them into the staff project list. Optional.
func (h *AdminHandler) SetDatabaseStates(lookup DatabaseStatesLookup) { h.databaseStates = lookup }

// SetDatabaseStates wires them into the staff project page. Optional.
func (h *AdminConsoleHandler) SetDatabaseStates(lookup DatabaseStatesLookup) {
	h.databaseStates = lookup
}

// SetDatabaseStates wires them into a project's service list. Optional.
func (h *ContainerProjectHandler) SetDatabaseStates(lookup DatabaseStatesLookup) {
	h.databaseStates = lookup
}

// SetDatabaseStates wires them into the read replica list. Optional.
func (h *ReplicaHandler) SetDatabaseStates(lookup DatabaseStatesLookup) { h.databaseStates = lookup }

// databaseStateOf is the state of one database that is meant to run; "" shows it as running.
type databaseStateOf func(projectID string) string

// markDatabaseState says it on the staff project page of a database meant to run.
func markDatabaseState(detail *adminconsole.ProjectDetail, stateOf databaseStateOf) {
	if detail == nil || !domain.IsActive(detail.DBStatus) {
		return
	}
	if state := stateOf(detail.ProjectID); state != "" {
		detail.DBStatus = state
	}
}

// withDatabaseStates is the services with the state of each running database that has one.
func withDatabaseStates(services []domain.ProjectService, stateOf databaseStateOf) []domain.ProjectService {
	marked := slices.Clone(services)
	for i := range marked {
		if marked[i].Kind == domain.ServiceDatabase && domain.IsActive(marked[i].Status) && !marked[i].NoDatabase {
			marked[i].DatabaseState = stateOf(marked[i].ID)
		}
	}
	return marked
}

// readDatabaseStates reads the states once for a read. With the alerts unreadable nothing is known to be
// running, so every database reads unknown: the read still answers.
func readDatabaseStates(ctx context.Context, lookup DatabaseStatesLookup) databaseStateOf {
	if lookup == nil {
		return func(string) string { return "" }
	}
	states, err := lookup(ctx)
	if err != nil {
		log.Printf("WARN: database state lookup failed: %v", err)
		return func(string) string { return domain.DatabaseUnknown }
	}
	return func(projectID string) string { return states[projectID] }
}

// shownState is a state only of a database that is meant to run: a pause or a delete may be a minute ahead of
// the alert.
func shownState(stateOf databaseStateOf, inst *domain.DatabaseInstance) string {
	if !domain.IsActive(inst.Status) || inst.NoDatabase {
		return ""
	}
	return stateOf(inst.ProjectID)
}
