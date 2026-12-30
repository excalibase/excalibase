package main

import (
	"context"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// stuckAccountList is the console's list of account deletions that cannot finish (EXC-1127), read through the
// same store, thresholds and blockers the sweep's alerts use, so the list and the alerts never disagree.
type stuckAccountList struct{ store accountdelete.StuckStore }

func (l stuckAccountList) StuckAccountDeletions(ctx context.Context) ([]adminconsole.StuckAccountBrief, error) {
	stuck, err := l.store.StuckDeletions(ctx, accountdelete.StuckAfter)
	if err != nil {
		return nil, err
	}
	briefs := make([]adminconsole.StuckAccountBrief, len(stuck))
	for i, item := range stuck {
		briefs[i] = stuckBrief(item)
	}
	return briefs, nil
}

func stuckBrief(item accountdelete.Stuck) adminconsole.StuckAccountBrief {
	brief := adminconsole.StuckAccountBrief{UserID: item.UserID, Email: item.Email, DeleteNow: item.DeleteNow, RequestedAt: item.RequestedAt,
		DueAt: item.DueAt, DeadlineAt: item.DeadlineAt(), Phase: stuckPhaseName(item.Phase()), DaysLeft: item.DaysLeft(),
		HolderNotified: item.Notified, Blockers: make([]adminconsole.StuckBlockerBrief, len(item.Blockers))}
	for i, b := range item.Blockers {
		brief.Blockers[i] = adminconsole.StuckBlockerBrief{Kind: b.Kind, ProjectID: b.ProjectID, ProjectName: b.ProjectName,
			OrgID: b.OrgID, OrgName: b.OrgName, Status: b.Status, Reason: b.Reason()}
	}
	return brief
}

func stuckPhaseName(phase accountdelete.Phase) string {
	switch phase {
	case accountdelete.PhaseDeadlineNear:
		return "deadline_near"
	case accountdelete.PhaseDeadlinePassed:
		return "deadline_passed"
	}
	return "stuck"
}

// mountAttention serves the console's needs-attention lists, with the list of account deletions that cannot
// finish where the deletion is wired.
func mountAttention(r chi.Router, d *handlerDeps) {
	if d.accountDelete.stuckAccounts != nil {
		d.adminAttentionHandler.WithStuckAccounts(d.accountDelete.stuckAccounts)
	}
	d.adminAttentionHandler.Routes(r)
	// Behind the card's own gate, which Routes has just put on this router.
	if h := d.accountDelete.handler; h != nil {
		h.StuckHandOverRoutes(r)
	}
}

// stuckReporting wires what a deletion that cannot finish reports to (EXC-1127): the store that finds it, the mail
// to the holder, and, where the platform keeps alerts, the platform alerts the admins are mailed about.
func stuckReporting(deps accountdelete.Deps, store accountdelete.StuckStore, mail accountdelete.StuckNotifier,
	alerts *service.AlertingService, notifier func() service.AlertNotifier) accountdelete.Deps {
	deps.Stuck, deps.StuckMail = store, mail
	if alerts != nil {
		deps.StuckAlerts = service.NewAccountDeletionAlerts(alerts, notifier())
	}
	return deps
}
