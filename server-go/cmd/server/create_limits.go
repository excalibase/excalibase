package main

import (
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
)

// Project and database creates one person, and one org, may attempt per hour (EXC-1131). A failed create holds
// no plan slot, so this is what bounds the resources a run of failures uses.
const (
	createsPerUserPerHour = 20
	createsPerOrgPerHour  = 30
)

func newCreateBudget(counter ratelimit.Counter) *handler.CreateBudget {
	return handler.NewCreateBudget(counter, createsPerUserPerHour, createsPerOrgPerHour)
}

// wireCreateBudget gives every handler that creates a project or a database the one budget.
func wireCreateBudget(d *handlerDeps) {
	if d.provHandler != nil {
		d.provHandler.SetCreateBudget(d.createBudget)
	}
	if d.backupHandler != nil {
		d.backupHandler.SetCreateBudget(d.createBudget)
	}
	if d.retainedBackups != nil {
		d.retainedBackups.SetCreateBudget(d.createBudget)
	}
	if d.containerProjects != nil {
		d.containerProjects.SetCreateBudget(d.createBudget)
	}
}
